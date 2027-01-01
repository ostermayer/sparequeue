package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/setup"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/worker"
)

func TestCLIExistingModelPathsAndSources(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir()) // on macOS /tmp is a link
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("HF_HOME", "")
	t.Setenv("HF_HUB_CACHE", "")
	t.Setenv("LLAMA_CACHE", "")

	stateDir := filepath.Join(home, "state")
	runDir := filepath.Join(home, "run")
	lmsDir := filepath.Join(home, ".lmstudio", "models", "pub")
	customDir := filepath.Join(home, "my-ggufs")
	for _, d := range []string{stateDir, runDir, lmsDir, customDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	fileA := filepath.Join(lmsDir, "demo.gguf")
	fileB := filepath.Join(customDir, "custom-1b.gguf")
	if err := os.WriteFile(fileA, []byte("GGUF-demo"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte("GGUF-custom"), 0o600); err != nil {
		t.Fatal(err)
	}

	paths := config.Paths{State: stateDir, Run: runDir}
	cfg := &config.Worker{Name: "w1", ModelFolder: filepath.Join(stateDir, "models"), LlamaFolder: filepath.Join(stateDir, "llama")}

	// sq models lists LM Studio model with its source.
	var out bytes.Buffer
	if err := (command{action: "models"}).runModels(t.Context(), paths, cfg, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "demo") || !strings.Contains(out.String(), "[LM Studio]") {
		t.Fatalf("sq models output missing source:\n%s", out.String())
	}

	// sq model /path/folder adds folder without needing a config file.
	ln, err := transport.Listen(worker.ControlSocket(paths))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var setupPath atomic.Value
	go transport.Serve(t.Context(), ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/models/add":
			var req struct{ Path string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			isDir, resolved, err := worker.AddModelSource(stateDir, req.Path)
			if err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"dir": isDir, "path": resolved})
		case "/setup":
			var req setup.Request
			_ = json.NewDecoder(r.Body).Decode(&req)
			setupPath.Store(req.Path)
			w.WriteHeader(http.StatusNoContent)
		case "/status":
			_ = json.NewEncoder(w).Encode(worker.Status{Setup: &setup.Progress{Active: false, Phase: "done"}})
		default:
			http.NotFound(w, r)
		}
	}))

	out.Reset()
	if err := (command{action: "model", model: customDir}).runModelCommand(t.Context(), paths, cfg, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Added model folder") {
		t.Fatalf("unexpected folder add output: %s", out.String())
	}

	// sq model /path/file.gguf activates and tests the file in place.
	out.Reset()
	if err := (command{action: "model", model: fileB}).runModelCommand(t.Context(), paths, cfg, &out); err != nil {
		t.Fatal(err)
	}
	if got, _ := setupPath.Load().(string); got != fileB {
		t.Fatalf("expected /setup path=%q, got %q", fileB, got)
	}
	if !strings.Contains(out.String(), "Model ready: custom-1b") {
		t.Fatalf("unexpected file select output: %s", out.String())
	}
}
