package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/transport"
)

func AskStatus(ctx context.Context, p config.Paths) (Status, error) {
	var s Status
	err := transport.Ask(ctx, ControlSocket(p), "GET", "/status", &s)
	return s, err
}

func Observe(ctx context.Context, p config.Paths) (Status, error) {
	var s Status
	err := transport.Ask(ctx, ControlSocket(p), "GET", "/observe", &s)
	return s, err
}

func Post(ctx context.Context, p config.Paths, path string, value, reply any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, stopTimeout+10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", "http://local"+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	client, err := transport.ControlClient(ControlSocket(p))
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
		return transport.ErrNotRunning
	}
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return errors.New(strings.TrimSpace(string(b)))
	}
	if reply != nil {
		return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(reply)
	}
	return nil
}

// Detached startup keeps all three terminal descriptors out of the child.
// The control socket is the readiness handshake.
func EnsureControl(ctx context.Context, p config.Paths) error {
	return EnsureBackground(ctx, "worker", "control", func(ctx context.Context) error { _, err := AskStatus(ctx, p); return err })
}

// EnsureBackground starts one detached copy of the current binary. Both
// roles signal readiness by answering on their own control socket.
func EnsureBackground(ctx context.Context, role, action string, check func(context.Context) error) error {
	if err := check(ctx); !errors.Is(err, transport.ErrNotRunning) {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, role, action)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		if err := check(ctx); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ended:
			if err := check(ctx); err == nil {
				return nil
			}
			return errors.New("check startup with sq " + role + " run")
		case <-time.After(40 * time.Millisecond):
		}
	}
}

func AskStop(ctx context.Context, p config.Paths) error {
	return StopBackground(ctx, ControlSocket(p), filepath.Join(p.Run, "worker.lock"))
}

func StopBackground(ctx context.Context, socket, lockPath string) error {
	ctx, cancel := context.WithTimeout(ctx, stopTimeout+5*time.Second)
	defer cancel()
	if err := transport.Ask(ctx, socket, "POST", "/stop", nil); err != nil {
		return err
	}
	for {
		lock, err := files.Lock(lockPath)
		if err == nil {
			return lock.Close()
		}
		if !errors.Is(err, files.ErrLocked) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}
