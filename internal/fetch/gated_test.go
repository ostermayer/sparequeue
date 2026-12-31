package fetch

import (
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGatedDownloadReturnsErrGated(t *testing.T) {
	c := Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusForbidden,
				Status:     "403 Forbidden",
				Body:       io.NopCloser(strings.NewReader("gated")),
				Header:     make(http.Header),
				Request:    r,
			}, nil
		}),
	}
	err := c.Download(t.Context(), File{URL: "https://huggingface.co/org/repo/resolve/main/file.gguf", Size: 10, SHA256: strings.Repeat("a", 64)}, filepath.Join(t.TempDir(), "f.part"), nil)
	if !errors.Is(err, ErrGated) {
		t.Fatalf("Download on HTTP 403 = %v, want ErrGated", err)
	}
}
