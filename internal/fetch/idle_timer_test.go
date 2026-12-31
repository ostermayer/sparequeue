package fetch

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"testing"
	"time"
)

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestIdleTimerStopsAfterEOF(t *testing.T) {
	origIdle := downloadIdleTimeout
	origHook := beforeHashHook
	downloadIdleTimeout = 40 * time.Millisecond
	beforeHashHook = func() { time.Sleep(120 * time.Millisecond) }
	t.Cleanup(func() {
		downloadIdleTimeout = origIdle
		beforeHashHook = origHook
	})

	data := []byte("GGUF-small-payload")
	sum := fmt.Sprintf("%x", sha256.Sum256(data))
	c := Client{
		Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode:    200,
				Body:          io.NopCloser(bytes.NewReader(data)),
				ContentLength: int64(len(data)),
				Header:        http.Header{"ETag": {`"1"`}},
			}, nil
		}),
		Space: func(string) (int64, error) { return 1 << 30, nil },
	}
	dst := filepath.Join(t.TempDir(), "model.gguf")
	if err := c.Download(t.Context(), File{URL: "https://huggingface.co/a/b/resolve/1/m.gguf", Size: int64(len(data)), SHA256: sum}, dst, nil); err != nil {
		t.Fatalf("Download cancelled during post-EOF local verification: %v", err)
	}
}
