package pool

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/transport"
)

type relay struct{ net.Conn }

func (r relay) Write(p []byte) (int, error) {
	sent := 0
	for len(p) > 0 {
		if sent == 0 {
			time.Sleep(3 * time.Millisecond)
		}
		n, err := r.Conn.Write(p[:min(len(p), 1100)])
		sent += n
		if err != nil {
			return sent, err
		}
		p = p[n:]
	}
	return sent, nil
}

func TestSmallMTUSlowRelay(t *testing.T) {
	socket := filepath.Join(shortDir(t), "relay.sock")
	ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
	defer stop()
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	go transport.AcceptConn(ctx, socket, relay{a})
	go transport.Offer(ctx, relay{b}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(w, r.Body)
	}))
	waitSocket(t, socket)
	body := bytes.Repeat([]byte("large request"), 150000)
	req, err := http.NewRequestWithContext(ctx, "POST", "http://worker/upload", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	client := transport.Client(socket)
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil || !bytes.Equal(got, body) {
		t.Fatal(err, len(got))
	}
}
