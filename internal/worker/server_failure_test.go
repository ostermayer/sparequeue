package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/setup"
)

func TestServerFailureIncludesRealLastLinesAndNeverEmpty(t *testing.T) {
	// Loader error must appear on the first line so single-line surfaces (nextStep, sq model, setup progress) keep it.
	var m model
	_, _ = m.log.Write([]byte("loading\n/tmp/llama-server: error while loading shared libraries: libssl.so.3: cannot open shared object file\n"))
	err := m.failure()
	firstLine, _, _ := strings.Cut(err.Error(), "\n")
	if !strings.Contains(firstLine, "libssl.so.3") || !strings.Contains(firstLine, "Its last lines:") {
		t.Fatalf("failure first line lost loader error: %q", err.Error())
	}

	// Empty server output must say "It printed nothing." and never print an empty "Its last lines:".
	var mEmpty model
	_, _ = mEmpty.log.Write([]byte("   \n\t\n"))
	errEmpty := mEmpty.failure()
	if strings.Contains(errEmpty.Error(), "Its last lines:") || !strings.Contains(errEmpty.Error(), "It printed nothing.") {
		t.Fatalf("empty failure = %q, want 'It printed nothing.'", errEmpty.Error())
	}
}

func TestWorkerTestWithoutModelGivesClearMessage(t *testing.T) {
	dir := t.TempDir()
	llamaDir := filepath.Join(dir, "llama")
	if err := os.MkdirAll(llamaDir, 0o700); err != nil {
		t.Fatal(err)
	}
	w := Worker{
		Paths:  config.Paths{State: filepath.Join(dir, "state"), Run: filepath.Join(dir, "run")},
		Config: config.Worker{Name: "w1", LlamaFolder: llamaDir, Model: ""},
	}
	err := w.Test(t.Context())
	if err == nil || err.Error() != "Select a model with sq model first." {
		t.Fatalf("w.Test without model = %v, want 'Select a model with sq model first.'", err)
	}
}

func TestApplySkipsEnableAfterLinkEndedAndStatusMapsInactive(t *testing.T) {
	p := newProxy("m", 1)
	p.set(llm.Inactive, "")
	p.offline.Store(true)
	dead := make(chan struct{})
	close(dead)
	c := &control{
		ctx:      t.Context(),
		proxy:    p,
		linkDone: dead,
	}
	c.mu.Lock()
	c.apply()
	st := c.status()
	c.mu.Unlock()
	if p.cycle.Load() != nil {
		t.Fatal("apply() started a new cycle even though linkDone was closed")
	}
	if st.Phase != "problem" || !strings.Contains(st.Detail, "sq start") {
		t.Fatalf("status after lost ssh link: phase=%q detail=%q", st.Phase, st.Detail)
	}
}

func TestServerSetupUsesCurrentConfigAndSetsSetupModel(t *testing.T) {
	dir, llamaDir, modelA, paths := setupControlTestEnv(t)
	modelB := filepath.Join(dir, "b.gguf")
	if err := os.WriteFile(modelB, []byte("GGUF1234"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Case 1: model cleared while downloading -> no test runs.
	c1 := &control{
		ctx:    t.Context(),
		worker: Worker{Paths: paths, Config: config.Worker{Name: "w1", PoolOnly: true, LlamaFolder: llamaDir, ModelFolder: dir, Model: ""}},
		setup:  &setup.Progress{Active: true, Phase: "llama"},
	}
	var ran1 atomic.Bool
	if _, err := c1.finishServerSetup(t.Context(), llamaDir, paths, paths.State, func(context.Context, Worker, func(string)) error {
		ran1.Store(true)
		return nil
	}); err != nil {
		t.Fatalf("finishServerSetup(no model): %v", err)
	}
	if ran1.Load() {
		t.Fatal("server setup ran sandbox test even though model was cleared")
	}

	// Case 2: current config has modelB (not stale modelA); setupModel is set during test and cleared after.
	c2 := &control{
		ctx:    t.Context(),
		worker: Worker{Paths: paths, Config: config.Worker{Name: "w1", PoolOnly: true, LlamaFolder: llamaDir, ModelFolder: dir, Model: modelB}},
		setup:  &setup.Progress{Active: true, Phase: "llama"},
	}
	_ = modelA
	var testedModel, seenSetupModel string
	if _, err := c2.finishServerSetup(t.Context(), llamaDir, paths, paths.State, func(_ context.Context, w Worker, _ func(string)) error {
		testedModel = w.Config.Model
		c2.mu.Lock()
		seenSetupModel = c2.setupModel
		c2.mu.Unlock()
		return nil
	}); err != nil {
		t.Fatalf("finishServerSetup(modelB): %v", err)
	}
	if testedModel != modelB || seenSetupModel != modelB {
		t.Fatalf("testedModel=%q seenSetupModel=%q, want %q", testedModel, seenSetupModel, modelB)
	}
	if c2.setupModel != "" {
		t.Fatalf("setupModel not cleared after server setup: %q", c2.setupModel)
	}
}
