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
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/files"
)

func shortFolder(t *testing.T) string {
	t.Helper()
	folder, err := os.MkdirTemp("", "s")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(folder) })
	return folder
}

// tunnel connects both ends with pipes in place of ssh. Closing the returned pipe cuts the connection.
func tunnel(t *testing.T, handler http.Handler) (socket string, cut func(), accepted chan error) {
	t.Helper()
	socket = filepath.Join(shortFolder(t), "worker-1.sock")
	toWorker, fromHub := io.Pipe()
	toHub, fromWorker := io.Pipe()
	accepted = make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { accepted <- Accept(ctx, socket, toHub, fromHub) }()
	worker := &pipe{Reader: toWorker, Writer: fromWorker, close: func() error { return errors.Join(fromWorker.Close(), toWorker.Close()) }}
	go func() { _ = Offer(ctx, worker, handler) }()
	waitForSocket(t, socket)
	return socket, func() { worker.Close() }, accepted
}

func waitForSocket(t *testing.T, socket string) {
	t.Helper()
	for range 200 {
		if connection, err := net.Dial("unix", socket); err == nil {
			connection.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no socket")
}

func TestRequestsGoThroughAtTheSameTime(t *testing.T) {
	release := make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	socket, _, _ := tunnel(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status" {
			return
		}
		fmt.Fprint(w, "first ")
		if err := http.NewResponseController(w).Flush(); err != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-release:
		}
		io.Copy(w, r.Body)
	}))
	client := Client(socket)
	defer client.CloseIdleConnections()
	first := make(chan error, 2)
	results := make(chan error, 2)
	for range 2 {
		go func() {
			req, _ := http.NewRequestWithContext(ctx, "POST", "http://worker/v1/chat/completions", strings.NewReader("last"))
			response, err := client.Do(req)
			if err != nil {
				first <- err
				return
			}
			defer response.Body.Close()
			if response.StatusCode != http.StatusOK {
				first <- errors.New(response.Status)
				return
			}
			start := make([]byte, 6)
			_, err = io.ReadFull(response.Body, start)
			if err != nil || string(start) != "first " {
				first <- fmt.Errorf("first part %q, %v", start, err)
				return
			}
			first <- nil
			rest, err := io.ReadAll(response.Body)
			if err != nil || string(rest) != "last" {
				err = fmt.Errorf("second part %q, %v", rest, err)
			}
			results <- err
		}()
	}
	// Neither response can finish before both have started.
	for range 2 {
		if err := <-first; err != nil {
			t.Fatal(err)
		}
	}
	close(release)
	for range 2 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if info, _ := os.Stat(filepath.Dir(socket)); info.Mode().Perm() != files.FolderMode {
		t.Errorf("the folder has the mode %v", info.Mode())
	}
}

func TestACutConnectionEndsTheRequestAndTheSocket(t *testing.T) {
	arrived := make(chan struct{})
	socket, cut, accepted := tunnel(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/status" {
			close(arrived)
			<-r.Context().Done()
		}
	}))
	failed := make(chan error, 1)
	go func() {
		response, err := Client(socket).Get("http://worker/x")
		if err == nil && response.StatusCode == http.StatusBadGateway {
			err = ErrLost
		}
		failed <- err
	}()
	<-arrived
	cut()
	if err := <-failed; err == nil {
		t.Error("the request gave no error")
	}
	select {
	case <-accepted:
	case <-time.After(5 * time.Second):
		t.Fatal("the hub still accepts")
	}
	if _, err := net.Dial("unix", socket); err == nil {
		t.Error("the socket is still there")
	}
}

func TestASecondConnectionIsRefused(t *testing.T) {
	socket, _, _ := tunnel(t, http.NotFoundHandler())
	_, output := io.Pipe()
	if err := Accept(t.Context(), socket, strings.NewReader(""), output); !errors.Is(err, files.ErrLocked) {
		t.Errorf("got %v", err)
	}
}

func TestHostileBytesEndTheConnection(t *testing.T) {
	socket := filepath.Join(shortFolder(t), "s")
	reader, writer := io.Pipe()
	go io.Copy(io.Discard, reader)
	hostile := strings.NewReader(strings.Repeat("\xff\x00HTTP/1.1 200 OK\r\n\r\n", 1000))
	done := make(chan error, 1)
	go func() { done <- Accept(t.Context(), socket, hostile, writer) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("it goes on")
	}
}

// A small program takes the place of ssh and shows what it got.
func TestSSHGetsTheSafeOptions(t *testing.T) {
	folder := shortFolder(t)
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$0.arguments\"\nprintf '\\033[31mno\\n' >&2\nexit 255\n"
	if err := os.WriteFile(filepath.Join(folder, "ssh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", folder+":"+os.Getenv("PATH"))
	var problems strings.Builder
	err := OfferOverSSH(t.Context(), "hub", "worker-1", http.NotFoundHandler(), &problems)
	if err == nil || problems.String() != "[31mno\n" {
		t.Errorf("%v, %q", err, problems.String())
	}
	got, _ := os.ReadFile(filepath.Join(folder, "ssh.arguments"))
	if !strings.HasSuffix(string(got), "--\nhub\nsq\naccept\nworker-1\n") || !strings.Contains(string(got), "ForwardAgent=no") {
		t.Errorf("%s", got)
	}
}
