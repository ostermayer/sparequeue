// Package transport connects a worker with the hub. The worker opens the only connection. HTTP/2 runs over the
// standard input and output of ssh, and the hub gets one UNIX socket for each worker.
package transport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/ostermayer/sparequeue/internal/files"
)

const (
	maxSocketPath  = 103 // macOS allows 104 bytes with the zero at the end
	headerTimeout  = 10 * time.Second
	maxHeaderBytes = 64 << 10
)

// Listen makes a socket in a private folder. The caller must hold a lock, because an old socket is replaced.
func Listen(path string) (net.Listener, error) {
	if len(path) > maxSocketPath {
		return nil, fmt.Errorf("the path %s is too long for a UNIX socket", path)
	}
	if err := files.PrivateFolder(filepath.Dir(path)); err != nil {
		return nil, err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return net.Listen("unix", path)
}

// LockSocket makes sure that only one worker with this name is connected.
func LockSocket(path string) (*files.FileLock, error) {
	if err := files.PrivateFolder(filepath.Dir(path)); err != nil {
		return nil, err
	}
	lock, err := files.Lock(path + ".lock")
	if errors.Is(err, files.ErrLocked) {
		return nil, fmt.Errorf("a worker with this name is already connected: %w", err)
	}
	return lock, err
}

// Client talks HTTP to a UNIX socket and to nothing else.
func Client(path string) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", path)
			},
			DisableCompression:     true, // a small answer must not become a huge one
			MaxResponseHeaderBytes: maxHeaderBytes,
			MaxIdleConns:           2,
			IdleConnTimeout:        time.Minute,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// Serve answers requests until ctx ends.
func Serve(ctx context.Context, listener net.Listener, handler http.Handler) error {
	server := newServer(handler)
	stop := context.AfterFunc(ctx, func() { server.Close() })
	defer stop()
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func newServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler: handler, ReadHeaderTimeout: headerTimeout, MaxHeaderBytes: maxHeaderBytes,
		ErrorLog: discardLog, // the errors of a client are not ours, and could hold hostile text
	}
}

// pipe makes a connection out of two streams, such as the standard input and output of ssh.
type pipe struct {
	io.Reader
	io.Writer
	close func() error
}

func (p *pipe) Close() error                     { return p.close() }
func (p *pipe) LocalAddr() net.Addr              { return pipeAddress{} }
func (p *pipe) RemoteAddr() net.Addr             { return pipeAddress{} }
func (p *pipe) SetDeadline(time.Time) error      { return nil } // pings of HTTP/2 find a dead connection
func (p *pipe) SetReadDeadline(time.Time) error  { return nil }
func (p *pipe) SetWriteDeadline(time.Time) error { return nil }

type pipeAddress struct{}

func (pipeAddress) Network() string { return "pipe" }
func (pipeAddress) String() string  { return "pipe" }
