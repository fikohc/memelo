package storage

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/minio/minio-go/v7"
)

func TestIsNoSuchKey(t *testing.T) {
	gcsMissing := minio.ErrorResponse{StatusCode: http.StatusNotFound, Code: "NoSuchKey", Message: "The specified key does not exist."}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"missing key", gcsMissing, true},
		{"wrapped missing key", fmt.Errorf("delete: %w", gcsMissing), true},
		{"missing bucket", minio.ErrorResponse{StatusCode: http.StatusNotFound, Code: "NoSuchBucket"}, false},
		{"access denied", minio.ErrorResponse{StatusCode: http.StatusForbidden, Code: "AccessDenied"}, false},
		{"network", errors.New("dial tcp: connection refused"), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := isNoSuchKey(c.err); got != c.want {
				t.Errorf("isNoSuchKey(%v) = %v, want %v", c.err, got, c.want)
			}
		})
	}
}
