package storage

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

const (
	DefaultUploadPartSize int64 = 64 * 1024 * 1024
	minUploadPartSize     int64 = 5 * 1024 * 1024
	maxUploadPartSize     int64 = 5 * 1024 * 1024 * 1024
	MaxUploadParts              = 10_000
)

// ParseUploadPartSize validates an explicitly configured S3 part size in bytes.
func ParseUploadPartSize(value string) (int64, error) {
	size, err := strconv.ParseInt(value, 10, 64)
	if err != nil || size < minUploadPartSize || size > maxUploadPartSize {
		return 0, fmt.Errorf("UPLOAD_PART_SIZE_BYTES must be an integer from %d to %d", minUploadPartSize, maxUploadPartSize)
	}
	return size, nil
}

// UploadPartSize is the configured threshold and size for multipart chunks.
func (s *Storage) UploadPartSize() int64 {
	return s.partSize
}

func (s *Storage) CreateMultipartUpload(ctx context.Context, key, contentType string) (string, error) {
	result, err := s.client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
		Bucket:      aws.String(s.bucket),
		Key:         aws.String(key),
		ContentType: aws.String(contentType),
	})
	if err != nil {
		return "", err
	}
	if aws.ToString(result.UploadId) == "" {
		return "", fmt.Errorf("storage did not return a multipart upload ID")
	}
	return *result.UploadId, nil
}

func (s *Storage) PresignUploadPart(ctx context.Context, key, uploadID string, number int32, size int64, expiry time.Duration) (string, error) {
	req, err := s.presigner.PresignUploadPart(ctx, &s3.UploadPartInput{
		Bucket:        aws.String(s.bucket),
		Key:           aws.String(key),
		UploadId:      aws.String(uploadID),
		PartNumber:    aws.Int32(number),
		ContentLength: aws.Int64(size),
	}, s3.WithPresignExpires(expiry))
	if err != nil {
		return "", err
	}
	return req.URL, nil
}

func (s *Storage) ListParts(ctx context.Context, key, uploadID string) ([]types.Part, error) {
	pages := s3.NewListPartsPaginator(s.client, &s3.ListPartsInput{
		Bucket:   aws.String(s.bucket),
		Key:      aws.String(key),
		UploadId: aws.String(uploadID),
	})
	var parts []types.Part
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		parts = append(parts, page.Parts...)
	}
	return parts, nil
}

func (s *Storage) CompleteMultipartUpload(ctx context.Context, key, uploadID string, parts []types.CompletedPart) error {
	_, err := s.client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket:          aws.String(s.bucket),
		Key:             aws.String(key),
		UploadId:        aws.String(uploadID),
		MultipartUpload: &types.CompletedMultipartUpload{Parts: parts},
	})
	return err
}

func (s *Storage) AbortMultipartUpload(ctx context.Context, key, uploadID string) error {
	_, err := s.client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{
		Bucket:   aws.String(s.bucket),
		Key:      aws.String(key),
		UploadId: aws.String(uploadID),
	})
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) && apiErr.ErrorCode() == "NoSuchUpload" {
		return nil
	}
	return err
}

// MultipartPartCount returns the exact count for a nonempty object using the
// configured part size. Subtract before dividing to avoid int64 overflow.
func MultipartPartCount(size, partSize int64) (int32, error) {
	if size <= 0 || partSize < minUploadPartSize || partSize > maxUploadPartSize {
		return 0, fmt.Errorf("invalid multipart object or part size")
	}
	count := 1 + (size-1)/partSize
	if count > MaxUploadParts {
		return 0, fmt.Errorf("object needs more than %d parts at the configured part size", MaxUploadParts)
	}
	return int32(count), nil
}

func MultipartPartSize(size, partSize int64, number int32) (int64, error) {
	count, err := MultipartPartCount(size, partSize)
	if err != nil {
		return 0, err
	}
	if number < 1 || number > count {
		return 0, fmt.Errorf("invalid multipart part number")
	}
	if number == count {
		return size - int64(number-1)*partSize, nil
	}
	return partSize, nil
}

// ValidateMultipartParts checks the store's authoritative part listing against
// the upload plan and the opaque ETags returned to the uploader.
func ValidateMultipartParts(size, partSize int64, parts []types.Part, etags []string) ([]types.CompletedPart, error) {
	count, err := MultipartPartCount(size, partSize)
	if err != nil {
		return nil, err
	}
	if len(parts) != int(count) || len(etags) != len(parts) {
		return nil, fmt.Errorf("multipart upload does not have the expected number of parts")
	}
	completed := make([]types.CompletedPart, len(parts))
	for i, part := range parts {
		number := int32(i + 1)
		expectedSize, err := MultipartPartSize(size, partSize, number)
		if err != nil {
			return nil, err
		}
		if aws.ToInt32(part.PartNumber) != number || aws.ToInt64(part.Size) != expectedSize {
			return nil, fmt.Errorf("invalid multipart part number or size at part %d", number)
		}
		if etags[i] == "" || aws.ToString(part.ETag) != etags[i] {
			return nil, fmt.Errorf("ETag mismatch for part %d", number)
		}
		completed[i] = types.CompletedPart{PartNumber: part.PartNumber, ETag: part.ETag}
	}
	return completed, nil
}

// MultipartUploadIDs scopes orphan recovery to a key exclusively allocated to
// one upload plan. S3 treats the requested prefix as a prefix, so check every
// returned key for equality before handing its upload ID to cleanup.
func (s *Storage) MultipartUploadIDs(ctx context.Context, key string) ([]string, error) {
	pages := s3.NewListMultipartUploadsPaginator(s.client, &s3.ListMultipartUploadsInput{
		Bucket: aws.String(s.bucket),
		Prefix: aws.String(key),
	})
	var ids []string
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, upload := range page.Uploads {
			if aws.ToString(upload.Key) == key && aws.ToString(upload.UploadId) != "" {
				ids = append(ids, *upload.UploadId)
			}
		}
	}
	return ids, nil
}
