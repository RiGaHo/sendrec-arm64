package storage

import (
	"fmt"
	"strconv"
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
