package worker

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/history"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/sandbox"
	"github.com/ostermayer/sparequeue/internal/setup"
)

func TestFinishedDownloadDoesNotReplaceNewerModelOrStopJobAndBlocksRemove(t *testing.T) {
	dir, llamaDir, newModel, paths := setupControlTestEnv(t)
	modelA := filepath.Join(dir, "a.gguf")
	modelB := filepath.Join(dir, "b.gguf")
	for _, p := range []string{modelA, modelB} {
		if err := os.WriteFile(p, []byte("GGUF1234"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Case A: user selected modelB while newModel downloaded; activation must be skipped.
	var testRan atomic.Bool
	c := &control{
		ctx:    t.Context(),
		worker: Worker{Paths: paths, Config: config.Worker{LlamaFolder: llamaDir, ModelFolder: dir, Model: modelB}},
		setup:  &setup.Progress{Active: true, Phase: "model", Detail: "m"},
	}
	if _, _, err := c.activateDownloadedModel(t.Context(), dir, newModel, modelA, paths, paths.State, func(context.Context, Worker, func(string)) error {
		testRan.Store(true)
		return nil
	}); err != nil {
		t.Fatalf("activateDownloadedModel(newer choice): %v", err)
	}
	if testRan.Load() || c.worker.Config.Model != modelB {
		t.Fatalf("newer choice clobbered: testRan=%t model=%q", testRan.Load(), c.worker.Config.Model)
	}
	if c.setup.Detail != "Model ready. Select it with sq model m." {
		t.Fatalf("detail = %q, want skip notice", c.setup.Detail)
	}

	// Case B: active job running when download finishes; must not stop job or replace model.
	p := newProxy("a", 1)
	p.jobs["job-1"] = history.WorkerJob{Name: "job-1", Model: "a", Started: time.Now().UTC()}
	linkDone := make(chan struct{})
	var stopped atomic.Bool
	c2 := &control{
		ctx:        t.Context(),
		worker:     Worker{Paths: paths, Config: config.Worker{LlamaFolder: llamaDir, ModelFolder: dir, Model: modelA}},
		setup:      &setup.Progress{Active: true, Phase: "model", Detail: "m"},
		proxy:      p,
		disconnect: func() { stopped.Store(true); close(linkDone) },
		linkDone:   linkDone,
	}
	if _, _, err := c2.activateDownloadedModel(t.Context(), dir, newModel, modelA, paths, paths.State, func(context.Context, Worker, func(string)) error {
		testRan.Store(true)
		return nil
	}); err != nil {
		t.Fatalf("activateDownloadedModel(running job): %v", err)
	}
	if stopped.Load() || testRan.Load() || c2.worker.Config.Model != modelA {
		t.Fatalf("running job disrupted: stopped=%t testRan=%t model=%q", stopped.Load(), testRan.Load(), c2.worker.Config.Model)
	}
	if c2.setup.Detail != "Model ready. Select it with sq model m." {
		t.Fatalf("detail = %q, want skip notice", c2.setup.Detail)
	}

	// Case C: removing a model currently in a test or activation must be rejected.
	dlDir := filepath.Join(dir, ".sparequeue-downloads")
	if err := os.MkdirAll(dlDir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(newModel)
	sum := fmt.Sprintf("%x", sha256.Sum256(data))
	rec := fmt.Sprintf(`{"name":"m.gguf","size":%d,"sha256":%q}`, len(data), sum)
	if err := os.WriteFile(filepath.Join(dlDir, "m.gguf.receipt"), []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
	c3 := &control{
		ctx:        t.Context(),
		worker:     Worker{Paths: paths, Config: config.Worker{LlamaFolder: llamaDir, ModelFolder: dir}},
		setupModel: newModel,
	}
	if err := c3.removeModel("m"); err == nil {
		t.Fatal("removeModel allowed deleting a model currently being tested/activated")
	}
	if _, err := os.Stat(newModel); err != nil {
		t.Fatalf("model file was deleted despite active test: %v", err)
	}
}

func TestHardPowerCutoffsActImmediatelyWithoutDebounce(t *testing.T) {
	now := time.Now()
	ac := Supply{HasBattery: true, OnBattery: false, Percent: 100}

	// mains_power_only acts on the first battery reading (no 5s debounce).
	p1 := policy{
		PowerState: PowerState{Settings: config.Power{OnBattery: "ask", StartOnBattery: "ask", OnPower: "resume", MinBattery: 20, AskSeconds: 60}},
		mainsOnly:  true,
	}
	p1.start(now, ac, true)
	p1.sample(now.Add(100*time.Millisecond), Supply{HasBattery: true, OnBattery: true, Percent: 95}, true)
	if p1.reason() == "" {
		t.Fatal("mains_power_only waited for 5s debounce instead of pausing on first reading")
	}

	// min_battery acts on the first reading at or below threshold (no 5s debounce).
	p2 := policy{
		PowerState: PowerState{Settings: config.Power{OnBattery: "ask", StartOnBattery: "ask", OnPower: "resume", MinBattery: 40, AskSeconds: 60}},
	}
	p2.start(now, ac, true)
	p2.sample(now.Add(100*time.Millisecond), Supply{HasBattery: true, OnBattery: true, Percent: 35}, true)
	if p2.reason() == "" {
		t.Fatal("min_battery waited for 5s debounce instead of pausing on first reading")
	}

	// Normal ask question above min_battery still keeps the 5s debounce.
	p3 := policy{
		PowerState: PowerState{Settings: config.Power{OnBattery: "ask", StartOnBattery: "ask", OnPower: "resume", MinBattery: 40, AskSeconds: 60}},
	}
	p3.start(now, ac, true)
	p3.sample(now.Add(time.Second), Supply{HasBattery: true, OnBattery: true, Percent: 85}, true)
	if p3.reason() != "" || p3.Question != nil {
		t.Fatalf("normal battery question lost 5s debounce: reason=%q question=%+v", p3.reason(), p3.Question)
	}
	p3.sample(now.Add(6*time.Second), Supply{HasBattery: true, OnBattery: true, Percent: 85}, true)
	if p3.Question == nil {
		t.Fatal("normal battery question did not appear after 5s debounce")
	}
}

func TestExternalModelWithManagedLlamaAndUntestedFoundServer(t *testing.T) {
	base := realTempDir(t)
	stateDir := filepath.Join(base, "state")
	extDir := filepath.Join(base, "external")
	managedDir := setup.Installed(stateDir)
	for _, d := range []string{stateDir, extDir, managedDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	modelPath := filepath.Join(extDir, "ext.gguf")
	if err := os.WriteFile(modelPath, []byte("GGUF"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(managedDir, "llama-server"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	// External model with empty ModelFolder and managed LlamaFolder must pass missing() using explicit stateDir.
	cfg := config.Worker{LlamaFolder: managedDir, Model: modelPath}
	if steps := missing(cfg, stateDir); len(steps) != 0 {
		t.Fatalf("missing(cfg, stateDir) = %v, want empty", steps)
	}

	// A found server counts as present. Only a failed test makes setup offer our own build.
	state2 := filepath.Join(base, "state2")
	foundBin := filepath.Join(base, "found-bin")
	for _, d := range []string{state2, foundBin} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(foundBin, "llama-server"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", foundBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	wCfg := config.Worker{LlamaFolder: filepath.Join(state2, "llama")}
	needs := func() bool {
		t.Helper()
		plan := setup.Inspect(&config.Config{Worker: &wCfg}, state2)
		if plan.ExistingLlama != foundBin {
			t.Fatalf("ExistingLlama = %q, want %q", plan.ExistingLlama, foundBin)
		}
		return plan.NeedsLlama || plan.LlamaManual != ""
	}
	if needs() {
		t.Fatal("an untested found server must not ask for a download")
	}
	w := &Worker{Paths: config.Paths{State: state2}}
	found := sandbox.Spec{Llama: foundBin, LlamaSingleFiles: true}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	for _, step := range []struct {
		name   string
		ctx    context.Context
		spec   sandbox.Spec
		result error
		needs  bool
	}{
		{"cancelled test", cancelled, found, context.Canceled, false},
		{"model without tool calls", t.Context(), found, ErrNoToolCall, false},
		{"own server failed", t.Context(), sandbox.Spec{Llama: foundBin}, io.ErrUnexpectedEOF, false},
		{"found server failed", t.Context(), found, io.ErrUnexpectedEOF, true},
		{"found server passed", t.Context(), found, nil, false},
	} {
		if err := w.noteServer(step.ctx, step.spec, step.result); err != nil {
			t.Fatal(err)
		}
		if got := needs(); got != step.needs {
			t.Fatalf("after %s: needs own build = %t, want %t", step.name, got, step.needs)
		}
	}
}

func TestLostSSHLinkUnloadsModelAndStartReconnects(t *testing.T) {
	dir, llamaDir, modelPath, paths := setupControlTestEnv(t)
	p := newProxy("m", 1)
	p.set(llm.Available, "")
	cyDone := make(chan struct{})
	var halted atomic.Bool
	cy := &cycle{ctx: t.Context(), cancel: func() { halted.Store(true); close(cyDone) }, done: cyDone, released: make(chan struct{}, 1)}
	p.cycle.Store(cy)
	p.offline.Store(true)

	deadLink := make(chan struct{})
	close(deadLink)
	c := &control{
		ctx: t.Context(),
		worker: Worker{
			Paths:     paths,
			Out:       io.Discard,
			Config:    config.Worker{Name: "w1", Hub: "user@example", LlamaFolder: llamaDir, ModelFolder: dir, Model: modelPath, Slots: 1, Context: 4096},
			ReadPower: func(context.Context, bool) Supply { return Supply{} },
		},
		proxy:      p,
		disconnect: func() {},
		linkDone:   deadLink,
	}
	// Calling available() after linkDone closed must replace the dead proxy and reconnect.
	c.lockChange()
	err := c.available(false)
	newProxy := c.proxy
	c.inactive()
	c.mu.Unlock()
	if err != nil {
		t.Fatalf("available() after lost SSH link: %v", err)
	}
	if !halted.Load() {
		t.Fatal("dead proxy cycle was not halted before reconnect")
	}
	if newProxy == nil || newProxy == p {
		t.Fatal("available() did not replace dead SSH proxy to reconnect")
	}
}
