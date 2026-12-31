package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/kind"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/session"
	"github.com/ostermayer/sparequeue/internal/setup"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/tray"
	"github.com/ostermayer/sparequeue/internal/worker"
)

func TestRetryOnUnknownWorkerRejected(t *testing.T) {
	dir := t.TempDir()
	store, err := queue.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	k, err := kind.Load("", "task")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), queue.New{Name: "j1", Kind: k, Brief: []byte("hi")}); err != nil {
		t.Fatal(err)
	}
	c1, err := store.ClaimNext("m1")
	if err != nil || c1 == nil {
		t.Fatalf("claim: %v", err)
	}
	if _, err := c1.SettleOutcome(queue.Outcome{Worker: "w1", Model: "m1", Code: llm.ReasonOther, ForceFail: true}); err != nil {
		t.Fatal(err)
	}
	_ = c1.Close()
	cfg := &config.Config{Hub: &config.Hub{Workers: []config.Machine{{Name: "w1"}}}}
	var out bytes.Buffer
	err = (command{action: "retry", name: "j1", workerName: "misspelled-worker"}).job(
		t.Context(), config.Paths{State: dir, Run: filepath.Join(dir, "r")}, cfg, store, "", &out,
	)
	if err == nil || !strings.Contains(err.Error(), "misspelled-worker") {
		t.Fatalf("sq retry --on unknown worker succeeded or gave wrong error: %v", err)
	}
}

func TestTrayHistoryBlocksClearOnErrorAndClearsOnlyConfirmed(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "history-settings.json"), []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctrl := &iconController{
		paths: config.Paths{State: dir},
		cfg:   &config.Config{Hub: &config.Hub{}},
	}
	if _, err := ctrl.handleHistoryAction(tray.Item{Action: "history_clear"}); err == nil {
		t.Fatal("tray history_clear accepted confirmation after failed settings read")
	}
	if ctrl.confirm != "" {
		t.Fatalf("tray set confirm=%q despite preview error", ctrl.confirm)
	}

	// Valid settings: clear only confirmed job and keep a job that ends after confirmation prompt.
	if err := os.Remove(filepath.Join(dir, "history-settings.json")); err != nil {
		t.Fatal(err)
	}
	store, err := queue.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	k, _ := kind.Load("", "task")
	_ = store.Add(t.Context(), queue.New{Name: "old-tray", Kind: k, Brief: []byte("a")})
	c1, _ := store.ClaimNext("m1")
	_, _ = c1.SettleOutcome(queue.Outcome{Worker: "w1", Model: "m1", Code: llm.ReasonOther, ForceFail: true})
	_ = c1.Close()

	if _, err := ctrl.handleHistoryAction(tray.Item{Action: "history_clear"}); err != nil {
		t.Fatal(err)
	}
	_ = store.Add(t.Context(), queue.New{Name: "new-tray", Kind: k, Brief: []byte("b")})
	c2, _ := store.ClaimNext("m1")
	_, _ = c2.SettleOutcome(queue.Outcome{Worker: "w1", Model: "m1", Code: llm.ReasonOther, ForceFail: true})
	_ = c2.Close()

	if _, err := ctrl.confirmHistoryAction(tray.Item{Action: "history_clear"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get("old-tray"); err == nil {
		t.Fatal("confirmed old-tray was not cleared")
	}
	if _, err := store.Get("new-tray"); err != nil {
		t.Fatalf("unconfirmed new-tray was wrongly cleared: %v", err)
	}
}

func TestWaitReasonPrioritizesLiveHubAndWorkerState(t *testing.T) {
	job := queue.Job{
		Name:        "j1",
		Phase:       queue.Waiting,
		RetryStatus: "Trying again on w1 (1 of 3): cut off",
	}
	// Stopped hub takes priority over stale RetryStatus.
	gotStopped := waitReason(job, nil, transport.ErrNotRunning)
	if !strings.Contains(gotStopped, "hub is stopped") {
		t.Fatalf("waitReason with stopped hub=%q, want stopped message", gotStopped)
	}
	// Active running job on w2 takes priority over stale RetryStatus.
	machines := []hub.Machine{{Name: "w2", Model: "m2", State: llm.Working, Jobs: []hub.Running{{Name: "j1"}}}}
	gotRunning := waitReason(job, machines, nil)
	if !strings.Contains(gotRunning, "Running on w2") {
		t.Fatalf("waitReason with active w2=%q, want Running on w2", gotRunning)
	}
}

func TestLoginAndLauncherRejectControlCharsInExe(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	for _, bad := range []string{"/tmp/bad\nExec=evil", "/tmp/bad\rexe", "/tmp/bad\texe"} {
		var out bytes.Buffer
		if err := login("worker", true, bad, &out); err == nil {
			t.Fatalf("login accepted exe with control char %q", bad)
		}
		if err := launcher(bad, true, &out); err == nil {
			t.Fatalf("launcher accepted exe with control char %q", bad)
		}
	}
}

func TestSec8TrayOverviewAndSetupReload(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	store, err := queue.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	k, _ := kind.Load("", "task")
	_ = store.Add(t.Context(), queue.New{Name: "paused-job", Kind: k, Brief: []byte("a")})
	c1, _ := store.ClaimNext("m1")
	_ = c1.Log.Append(session.Event{Answer: &session.Answer{Message: llm.Message{Role: llm.Assistant, Content: "step"}}})
	_ = c1.Pause("w1", "m1", 1)
	_ = c1.Close()

	cfgPath := filepath.Join(dir, "config.json")
	newLlama := filepath.Join(stateDir, "llama", setup.Version)
	_ = os.MkdirAll(newLlama, 0o700)
	_ = os.WriteFile(filepath.Join(newLlama, "llama-server"), []byte("#!/bin/sh\n"), 0o755)
	_ = os.WriteFile(filepath.Join(newLlama, ".sparequeue-release"), []byte("sha"), 0o600)
	raw := `{"hub":{},"worker":{"name":"w1","pool_only":true,"llama_folder":"` + newLlama + `","model_folder":"` + filepath.Join(stateDir, "models") + `"}}`
	_ = os.WriteFile(cfgPath, []byte(raw), 0o600)
	t.Setenv("PATH", t.TempDir())

	ctrl := &iconController{
		paths: config.Paths{State: stateDir, Run: filepath.Join(dir, "r"), Config: cfgPath},
		cfg:   &config.Config{Hub: &config.Hub{}, Worker: &config.Worker{Name: "w1", PoolOnly: true, LlamaFolder: filepath.Join(stateDir, "llama")}},
	}
	lines := strings.Join(ctrl.hubOverviewLines(t.Context()), "\n")
	if !strings.Contains(lines, "Now") || strings.Contains(lines, "Next · 1") {
		t.Fatalf("tray overview counted paused job under Next instead of Now:\n%s", lines)
	}
	v := ctrl.view(t.Context(), true)
	if v.InstallLlamaMB != 0 {
		t.Fatalf("tray view did not reload config after setup: InstallLlamaMB=%d", v.InstallLlamaMB)
	}
	_ = worker.Status{}
}
