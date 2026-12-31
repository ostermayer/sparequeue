package ui

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/transport"
)

func TestUICreateInviteRejectsPublicWithoutFlagAndBlockedListener(t *testing.T) {
	base, err := os.MkdirTemp("", "sq-uiinv-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	stateDir, runDir := filepath.Join(base, "s"), filepath.Join(base, "r")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	paths := config.Paths{State: stateDir, Run: runDir}

	blocked := false
	ln, err := transport.Listen(hub.ControlSocket(paths))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/status", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("[]"))
	})
	mux.HandleFunc("/pool/reload", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/network", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]hub.Network{{Address: "127.0.0.1:7429", Active: !blocked, Blocked: blocked}})
	})
	go func() { _ = transport.Serve(t.Context(), ln, mux) }()

	// Case 1: Public listen address in hub.json without Public=true must be refused.
	ps, err := pool.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := ps.SetListen("8.8.8.8:7429", true); err != nil {
		t.Fatal(err)
	}
	// Strip Public=true from hub.json to simulate a public address without the setting.
	hubJSON := filepath.Join(stateDir, "pool", "hub.json")
	raw, err := os.ReadFile(hubJSON)
	if err != nil {
		t.Fatal(err)
	}
	var st pool.HubState
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	st.Public = false
	out, _ := json.Marshal(st)
	if err := os.WriteFile(hubJSON, out, 0o600); err != nil {
		t.Fatal(err)
	}
	l := Local{Paths: paths}
	if _, _, _, err := l.CreateInvite(t.Context()); err == nil || !strings.Contains(err.Error(), "private address") {
		t.Fatalf("CreateInvite allowed public address without Public=true: err=%v", err)
	}

	// Case 2: Blocked listener must be refused.
	if err := ps.SetListen("127.0.0.1:7429", false); err != nil {
		t.Fatal(err)
	}
	blocked = true
	if _, _, _, err := l.CreateInvite(t.Context()); err == nil || !strings.Contains(err.Error(), "free port") {
		t.Fatalf("CreateInvite allowed blocked listener: err=%v", err)
	}
}
