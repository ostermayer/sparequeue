package worker

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/transport"
)

// The peer of the private socket is the real server inside Bubblewrap.
func serverPID(t *testing.T, dir string) int {
	t.Helper()
	conn, err := net.Dial("unix", filepath.Join(dir, "model.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	raw, err := conn.(*net.UnixConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var cred *syscall.Ucred
	var getErr error
	if err = raw.Control(func(fd uintptr) {
		cred, getErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil || getErr != nil || cred.Pid <= 0 {
		t.Fatal(err, getErr)
	}
	return int(cred.Pid)
}

func TestPoolColdLoadAndInactive(t *testing.T) {
	w, _ := testWorker(t)
	w.Config.ModelFolder = filepath.Dir(w.Config.Model)
	w.Config.Model = ""
	w.Config.PoolOnly = true
	w.Paths.Config = filepath.Join(w.Home, "config.json")
	w.ReadPower = func(context.Context, bool) Supply { return mains }
	base, err := os.MkdirTemp("", "p")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	store, err := pool.Open(base)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err = store.SetListen(ln.Addr().String(), false); err != nil {
		t.Fatal(err)
	}
	token, _, _, err := store.CreateInvite("worker-2", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(base, "test.sock")
	hub := pool.Server{Store: store, Socket: func(string) string { return socket }}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 2)
	go func() { done <- hub.Serve(ctx, ln) }()
	go func() { done <- w.Serve(ctx, false) }()
	defer func() { cancel(); ln.Close(); <-done; <-done }()
	waitFor(t, func() bool { _, err := AskStatus(ctx, w.Paths); return err == nil })
	post := func(path string, v any) {
		t.Helper()
		if err := Post(ctx, w.Paths, path, v, nil); err != nil {
			t.Fatal(err)
		}
	}
	var res pool.JoinResult
	if err := Post(ctx, w.Paths, "/join", map[string]string{"invite": token}, &res); err != nil || res.Pending == nil {
		t.Fatalf("/join: res=%+v err=%v", res, err)
	}
	if _, _, err := store.AcceptPending(res.Pending.WorkerName, res.Pending.Code, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	post("/join/poll", nil)
	post("/model", map[string]string{"name": "fake-7b"})
	post("/available", map[string]bool{"available": true})
	client := llm.Client{HTTP: transport.Client(socket), Idle: time.Minute, MaxAnswer: 10000, Model: "fake-7b", Job: "one"}
	defer client.HTTP.CloseIdleConnections()
	waitFor(t, func() bool {
		s, err := client.Status(ctx)
		if err == nil && s.State == llm.Problem {
			st, _ := AskStatus(ctx, w.Paths)
			t.Fatal(st.Detail)
		}
		return err == nil && s.State == llm.Available
	})
	state := func() Status {
		s, err := AskStatus(ctx, w.Paths)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if s := state(); s.Loaded || !s.Hub || s.Name != "worker-2" || s.Joined == nil || len(s.Models) != 1 || !s.Models[0].Selected {
		t.Fatal(s)
	}
	if _, err := client.Answer(ctx, nil, nil); err != nil {
		t.Fatal(err)
	}
	pid := serverPID(t, w.Paths.Run)
	if s := state(); s.Phase != "working" || len(s.Jobs) != 1 || s.Jobs[0].Name != "one" {
		t.Fatal(s)
	}
	if err := client.Finished(ctx, "one"); err != nil {
		t.Fatal(err)
	}
	client.Job = "two"
	if _, err := client.Answer(ctx, nil, nil); err != nil {
		t.Fatal(err)
	}
	if serverPID(t, w.Paths.Run) != pid {
		t.Fatal("reloaded between jobs")
	}
	post("/inactive", nil)
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatal("server survived inactive", err)
	}
	if s := state(); s.State != llm.Inactive || s.Loaded || s.Hub {
		t.Fatal(s)
	}
	post("/leave", nil)
	if state().Joined != nil {
		t.Fatal("still joined")
	}
	if _, err := joined(w.Paths); err != nil {
		t.Fatal(err)
	}
}

func TestImmediateIdleUnload(t *testing.T) {
	w, _ := testWorker(t)
	w.Config.IdleMinutes = new(int)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- w.Start(ctx) }()
	defer func() { cancel(); <-done }()
	c := llm.Client{HTTP: transport.Client(HubSocket(w.Paths, w.Config.Name)), Job: "one", Idle: time.Minute, MaxAnswer: 10000}
	defer c.HTTP.CloseIdleConnections()
	waitFor(t, func() bool { s, err := c.Status(ctx); return err == nil && s.State == llm.Available })
	if _, err := c.Answer(ctx, nil, nil); err != nil {
		t.Fatal(err)
	}
	pid := serverPID(t, w.Paths.Run)
	if err := c.Finished(ctx, c.Job); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { s, err := AskStatus(ctx, w.Paths); return err == nil && !s.Loaded })
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatal("server survived idle", err)
	}
}
