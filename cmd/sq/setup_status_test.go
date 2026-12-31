package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/setup"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/worker"
)

func TestStatusShowsSetupProgressBeforeJoining(t *testing.T) {
	dir, err := os.MkdirTemp("", "sq-setup-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	runDir := filepath.Join(dir, "r")
	stateDir := filepath.Join(dir, "s")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := transport.Listen(filepath.Join(runDir, "worker.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		_ = transport.Serve(t.Context(), ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/status" {
				st := worker.Status{
					Name:  "fresh-w",
					Phase: "inactive",
					Setup: &setup.Progress{Active: true, Phase: "llama", Detail: "llama.cpp b13810", Done: 5 << 20, Total: 20 << 20},
				}
				_ = json.NewEncoder(w).Encode(st)
				return
			}
			http.NotFound(w, r)
		}))
	}()

	cfg := &config.Config{Worker: &config.Worker{Name: "fresh-w", PoolOnly: true}}
	var out bytes.Buffer
	if err := computerStatus(t.Context(), config.Paths{Run: runDir, State: stateDir}, cfg, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Setup:") || !strings.Contains(out.String(), "llama.cpp") {
		t.Fatalf("sq status hid active setup before joining:\n%s", out.String())
	}
}
