package transport

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"
)

// A worker can start its response before the last byte of the upload arrives.
// Force that order instead of relying on which goroutine happens to run first.
func TestEarlyResponsePreservesUpload(t *testing.T) {
	socket, _, _ := tunnel(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status" {
			return
		}
		fmt.Fprint(w, "ready")
		if err := http.NewResponseController(w).Flush(); err != nil {
			return
		}
		io.Copy(w, r.Body)
	}))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	in, out := io.Pipe()
	defer out.Close()
	context.AfterFunc(ctx, func() { out.CloseWithError(ctx.Err()) })
	req, err := http.NewRequestWithContext(ctx, "POST", "http://worker/upload", in)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Client(socket).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	prefix := make([]byte, 5)
	if _, err := io.ReadFull(res.Body, prefix); err != nil || string(prefix) != "ready" {
		t.Fatalf("before upload: %q, %v", prefix, err)
	}
	if _, err := io.WriteString(out, "last"); err != nil {
		t.Fatal(err)
	}
	out.Close()
	rest, err := io.ReadAll(res.Body)
	if err != nil || string(rest) != "last" {
		t.Fatalf("after upload: %q, %v", rest, err)
	}
}
