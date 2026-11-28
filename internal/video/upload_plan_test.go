package video

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/aws/smithy-go"
)

func TestUploadVerificationDistinguishesMissingObjectsFromStorageFailures(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want int
	}{
		{"missing", &smithy.GenericAPIError{Code: "NotFound"}, http.StatusBadRequest},
		{"unavailable", &smithy.GenericAPIError{Code: "ServiceUnavailable"}, http.StatusBadGateway},
		{"connection lost", errors.New("connection interrupted"), http.StatusBadGateway},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := uploadHeadErrorStatus(fmt.Errorf("head object: %w", tt.err)); got != tt.want {
				t.Fatalf("got HTTP %d, want %d", got, tt.want)
			}
		})
	}
}
