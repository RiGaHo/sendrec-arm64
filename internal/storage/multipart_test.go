package storage

import (
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

func TestParseUploadPartSize(t *testing.T) {
	if DefaultUploadPartSize != 67108864 {
		t.Fatalf("default = %d, want 67108864", DefaultUploadPartSize)
	}
	for _, tc := range []struct {
		value string
		want  int64
	}{
		{"5242880", 5 << 20},
		{"33554432", 32 << 20},
		{"67108864", 64 << 20},
		{"5368709120", 5 << 30},
		{"5242879", 0},
		{"5368709121", 0},
		{"999999999999999999999", 0},
		{"0", 0},
		{"-1", 0},
		{"64MiB", 0},
		{"", 0},
	} {
		t.Run(tc.value, func(t *testing.T) {
			got, err := ParseUploadPartSize(tc.value)
			if got != tc.want || (err != nil) != (tc.want == 0) {
				t.Fatalf("ParseUploadPartSize(%q) = (%d, %v), want size %d", tc.value, got, err, tc.want)
			}
		})
	}
}

func TestValidateMultipartParts(t *testing.T) {
	partSize := DefaultUploadPartSize
	tail := int64(40 << 20)
	first := types.Part{PartNumber: aws.Int32(1), Size: aws.Int64(partSize), ETag: aws.String("\"opaque-first\"")}
	last := types.Part{PartNumber: aws.Int32(2), Size: aws.Int64(tail), ETag: aws.String("\"opaque-last\"")}
	tags := []string{*first.ETag, *last.ETag}
	smallLast := last
	smallLast.Size = aws.Int64(tail - 1)
	for _, tc := range []struct {
		name  string
		parts []types.Part
		tags  []string
		valid bool
	}{
		{"valid", []types.Part{first, last}, tags, true},
		{"missing", []types.Part{first}, tags[:1], false},
		{"extra", []types.Part{first, last, last}, tags, false},
		{"out of order", []types.Part{last, first}, tags, false},
		{"duplicate part", []types.Part{first, first}, tags, false},
		{"wrong tail size", []types.Part{first, smallLast}, tags, false},
		{"wrong ETag", []types.Part{first, last}, []string{tags[0], "untrusted"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parts, err := ValidateMultipartParts(partSize+tail, partSize, tc.parts, tc.tags)
			if (err == nil) != tc.valid {
				t.Fatalf("validation returned %v, want valid=%t", err, tc.valid)
			}
			if tc.valid && (len(parts) != 2 || aws.ToString(parts[1].ETag) != tags[1]) {
				t.Fatalf("unexpected complete parts: %#v", parts)
			}
		})
	}
}

func TestMultipartPartCountAtS3Limit(t *testing.T) {
	size := DefaultUploadPartSize * MaxUploadParts
	if count, err := MultipartPartCount(size, DefaultUploadPartSize); err != nil || count != MaxUploadParts {
		t.Fatalf("part count = %d, %v", count, err)
	}
	if _, err := MultipartPartCount(size+1, DefaultUploadPartSize); err == nil {
		t.Fatal("accepted an object requiring 10001 parts")
	}
}
