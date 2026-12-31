package main

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/setup"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/worker"
)

func TestTrayPoolMembershipReadErrorNotOverwrittenByEmptyNotice(t *testing.T) {
	base, err := os.MkdirTemp("", "sq-tray-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	stateDir := filepath.Join(base, "s")
	runDir := filepath.Join(base, "r")
	poolDir := filepath.Join(stateDir, "pool")
	if err := os.MkdirAll(poolDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Corrupt hub.json so store.Workers() fails while combined hub+worker tray has c.notice == "".
	if err := os.WriteFile(filepath.Join(poolDir, "hub.json"), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctrl := &iconController{
		paths: config.Paths{State: stateDir, Run: runDir},
		cfg:   &config.Config{Hub: &config.Hub{}, Worker: &config.Worker{Name: "w1", PoolOnly: true}},
	}
	v := ctrl.view(t.Context(), false)
	if v.Notice != "Cannot read pool membership" {
		t.Fatalf("tray v.Notice = %q, want 'Cannot read pool membership'", v.Notice)
	}
}

type countingListener struct {
	net.Listener
	accepts atomic.Int32
}

func (l *countingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		l.accepts.Add(1)
	}
	return c, err
}

func TestTrayPollStopsOnUnknownShowsReasonOnceAndKeepsPendingFile(t *testing.T) {
	hubState, wrkState := t.TempDir(), t.TempDir()
	hStore, err := pool.Open(hubState)
	if err != nil {
		t.Fatal(err)
	}
	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := &countingListener{Listener: rawLn}
	defer ln.Close()
	if err := hStore.SetListen(ln.Addr().String(), false); err != nil {
		t.Fatal(err)
	}
	srv := &pool.Server{Store: hStore, Socket: func(string) string { return "" }}
	go func() { _ = srv.Serve(t.Context(), ln) }()

	// Start a real join so pending.json + pending-key.pem exist on worker, then wipe hub state so hub answers unknown.
	tok, _, _, err := hStore.CreateInvite("w1", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	res, err := pool.StartJoin(t.Context(), wrkState, tok, "w1")
	if err != nil || res.Pending == nil {
		t.Fatalf("StartJoin: %+v err=%v", res, err)
	}
	if _, err := hStore.RefusePending("w1", time.Now()); err != nil {
		t.Fatal(err)
	}
	// Remove refused history from hub by rewriting hub.json with empty pending/refused -> hub returns unknown (TLS alert).
	hubJSON := filepath.Join(hubState, "pool", "hub.json")
	raw, err := os.ReadFile(hubJSON)
	if err != nil {
		t.Fatal(err)
	}
	var st pool.HubState
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	st.Pending, st.Refused = nil, nil
	clean, _ := json.Marshal(st)
	if err := os.WriteFile(hubJSON, clean, 0o600); err != nil {
		t.Fatal(err)
	}

	ctrl := &iconController{paths: config.Paths{State: wrkState, Run: filepath.Join(wrkState, "no-run")}}
	ws := &worker.Status{Pending: res.Pending}
	before := ln.accepts.Load()
	ctrl.pollPending(t.Context(), ws)
	afterFirst := ln.accepts.Load()
	if afterFirst-before != 1 {
		t.Fatalf("first tray poll connections = %d, want 1", afterFirst-before)
	}
	if ctrl.notice != pool.ErrJoinUnknown.Error() {
		t.Fatalf("tray notice = %q, want %q", ctrl.notice, pool.ErrJoinUnknown.Error())
	}
	if _, err := os.Stat(filepath.Join(wrkState, "pool", "pending.json")); err != nil {
		t.Fatalf("pending.json was deleted on unknown: %v", err)
	}

	// Simulate next poll tick well after delay: tray must not poll again or re-show notice.
	ctrl.notice = ""
	ctrl.lastPoll = time.Time{}
	ctrl.pollPending(t.Context(), ws)
	if ln.accepts.Load() != afterFirst {
		t.Fatalf("tray polled again after unknown: accepts=%d want=%d", ln.accepts.Load(), afterFirst)
	}
	if ctrl.notice != "" {
		t.Fatalf("tray re-showed notice after unknown: %q", ctrl.notice)
	}
	if _, err := os.Stat(filepath.Join(wrkState, "pool", "pending.json")); err != nil {
		t.Fatalf("pending.json disappeared: %v", err)
	}
}

func TestActivateExistingModelCLIPrintsNotTested(t *testing.T) {
	base, err := os.MkdirTemp("", "sq-model-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	runDir := filepath.Join(base, "r")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := config.Paths{State: filepath.Join(base, "s"), Run: runDir}
	ln, err := transport.Listen(worker.ControlSocket(p))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/status", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(worker.Status{
			Setup: &setup.Progress{Active: false, Phase: "done", Untested: true},
		})
	})
	mux.HandleFunc("/setup", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	go func() { _ = transport.Serve(t.Context(), ln, mux) }()

	var out bytes.Buffer
	if err := activateExistingModelCLI(t.Context(), p, "/tmp/demo.gguf", &out, false); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "not tested") || !strings.Contains(got, "sq worker test") {
		t.Fatalf("expected 'not tested' message, got %q", got)
	}
	if strings.Contains(got, "Model ready") {
		t.Fatalf("must not print 'Model ready' when untested, got %q", got)
	}
}
