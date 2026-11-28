package storage

import "testing"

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
