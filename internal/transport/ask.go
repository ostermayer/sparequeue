package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// ErrNotRunning means that nobody listens on a control socket.
var ErrNotRunning = errors.New("it is not running")

// Only state readers may treat a service in shutdown like an absent one.
// A lost response to a mutation does not say whether it took effect.
var errStopping = errors.New("local service is stopping")

func Unavailable(err error) bool {
	return errors.Is(err, ErrNotRunning) || errors.Is(err, errStopping) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}

// ControlClient checks the existing run directory without creating it or
// changing permissions. A missing directory means no service is listening.
func ControlClient(socket string) (*http.Client, error) {
	dir := filepath.Dir(socket)
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotRunning
	}
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || int(stat.Uid) != os.Getuid() || info.Mode().Perm()&077 != 0 {
		return nil, fmt.Errorf("expected a private runtime folder owned by this user at %s", dir)
	}
	return Client(socket), nil
}

const (
	askTimeout = 5 * time.Second
	maxReply   = 16 << 20
)

// Ask makes one request to a control socket of this computer. The reply goes into answer, unless that is nil.
func Ask(ctx context.Context, socket, method, path string, answer any) error {
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, "http://local"+path, nil)
	if err != nil {
		return err
	}
	client, err := ControlClient(socket)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	response, err := client.Do(request)
	if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
		return ErrNotRunning
	} else if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusServiceUnavailable {
		return errStopping
	}
	if response.StatusCode >= http.StatusBadRequest {
		return fmt.Errorf("it answered with the status %d", response.StatusCode)
	}
	if answer == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(response.Body, maxReply)).Decode(answer)
}
