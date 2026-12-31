package ui

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/history"
	"github.com/ostermayer/sparequeue/internal/kind"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/session"
	"github.com/ostermayer/sparequeue/internal/setup"
	"github.com/ostermayer/sparequeue/internal/watch"
)

func TestUIHistoryFailedReadBlocksClearAndClearsOnlyConfirmed(t *testing.T) {
	dir := t.TempDir()
	// Make history-settings.json invalid so preview fails.
	if err := os.WriteFile(filepath.Join(dir, "history-settings.json"), []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := queue.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	local := Local{Store: store, Paths: config.Paths{State: dir}}
	st := State{View: ViewHistory, Snapshot: watch.Snapshot{Role: watch.Hub}, SelectedHistory: 2}
	st.Handle(t.Context(), KeyEnter, local)
	if st.ConfirmAction == "clear_history" {
		t.Fatal("UI opened clear_history confirmation after failed history read")
	}

	// With valid settings, clearing must remove ONLY the confirmed job and keep a newer ended job.
	if err := os.Remove(filepath.Join(dir, "history-settings.json")); err != nil {
		t.Fatal(err)
	}
	k, err := kind.Load("", "task")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), queue.New{Name: "old-job", Kind: k, Brief: []byte("a")}); err != nil {
		t.Fatal(err)
	}
	c1, err := store.ClaimNext("m1")
	if err != nil || c1 == nil {
		t.Fatalf("claim old-job: %v", err)
	}
	if _, err := c1.SettleOutcome(queue.Outcome{Worker: "w1", Model: "m1", Code: llm.ReasonOther, ForceFail: true}); err != nil {
		t.Fatal(err)
	}
	_ = c1.Close()
	st = State{View: ViewHistory, Snapshot: watch.Snapshot{Role: watch.Hub}, SelectedHistory: 2}
	st.Handle(t.Context(), KeyEnter, local)
	if st.ConfirmAction != "clear_history" {
		t.Fatalf("expected clear_history confirm, got %q notice=%q", st.ConfirmAction, st.Notice)
	}
	// A second job finishes AFTER the user saw the confirmation prompt.
	if err := store.Add(t.Context(), queue.New{Name: "new-job", Kind: k, Brief: []byte("b")}); err != nil {
		t.Fatal(err)
	}
	c2, err := store.ClaimNext("m1")
	if err != nil || c2 == nil {
		t.Fatalf("claim new-job: %v", err)
	}
	if _, err := c2.SettleOutcome(queue.Outcome{Worker: "w1", Model: "m1", Code: llm.ReasonOther, ForceFail: true}); err != nil {
		t.Fatal(err)
	}
	_ = c2.Close()
	st.Handle(t.Context(), KeyYes, local)
	if _, err := store.Get("old-job"); err == nil {
		t.Fatal("confirmed old-job was not cleared")
	}
	if _, err := store.Get("new-job"); err != nil {
		t.Fatalf("unconfirmed new-job was wrongly deleted: %v", err)
	}
	_ = history.Reference{}
}

func TestUIUsesHubHistoryFallback(t *testing.T) {
	dir := t.TempDir()
	local := Local{
		Paths: config.Paths{State: dir},
		Watch: &watch.Source{
			Config: &config.Config{
				Hub: &config.Hub{History: config.History{KeepDays: config.HistoryForever}},
			},
		},
	}
	got, err := local.LoadHistorySettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got.KeepDays != config.HistoryForever {
		t.Fatalf("LoadHistorySettings KeepDays=%d, want %d", got.KeepDays, config.HistoryForever)
	}
	sum, err := local.HistorySummary(t.Context(), watch.Hub)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Settings.KeepDays != config.HistoryForever {
		t.Fatalf("HistorySummary KeepDays=%d, want %d", sum.Settings.KeepDays, config.HistoryForever)
	}
}

func TestPowerQuestionHidesCancelSetupKey(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	st := State{
		Now:      now,
		Snapshot: watch.Snapshot{Role: watch.Worker, Running: true},
		Details: WorkerDetails{
			Setup: &setup.Progress{Active: true, Phase: "model", Detail: "qwen", Done: 10, Total: 100},
			Power: PowerState{Question: &PowerQuestion{ID: "q1", Prompt: "On battery?", Deadline: now.Add(time.Minute)}},
		},
	}
	rendered := strings.Join(Render(st, 80, 24), "\n")
	if strings.Contains(rendered, "c cancel setup") {
		t.Fatalf("renderWorker showed conflicting 'c cancel setup' while power question was active:\n%s", rendered)
	}
}

func TestModelPickerScrollsAt80x24(t *testing.T) {
	var models []ModelChoice
	for i := range 25 {
		models = append(models, ModelChoice{Name: fmt.Sprintf("model-%02d", i+1), SizeBytes: 1 << 30, Fits: true})
	}
	st := State{
		View:          ViewModels,
		SelectedModel: 24,
		Details:       WorkerDetails{Models: models},
	}
	rendered := strings.Join(Render(st, 80, 24), "\n")
	if !strings.Contains(rendered, "model-25") {
		t.Fatalf("selected model-25 not visible in 80x24 picker:\n%s", rendered)
	}
	if !strings.Contains(rendered, "more)") {
		t.Fatalf("hidden model count not shown in 80x24 picker:\n%s", rendered)
	}
}

func TestActiveJobsKeepNextAndDoneVisibleAt80x24(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	var jobs []watch.Running
	for i := range 20 {
		jobs = append(jobs, watch.Running{Name: fmt.Sprintf("job-%02d", i+1), Since: now.Add(-time.Minute)})
	}
	st := State{
		Now:      now,
		Snapshot: watch.Snapshot{Role: watch.Worker, Running: true, Machines: []watch.Machine{{Name: "w1", Model: "m1", State: llm.Working, Jobs: jobs}}},
		Details:  WorkerDetails{Phase: "working", Jobs: jobs},
	}
	rendered := strings.Join(Render(st, 80, 24), "\n")
	for _, want := range []string{"Now", "Next", "Done", "more)"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("worker 80x24 view missing %q:\n%s", want, rendered)
		}
	}
}

func TestFailedJobShowsTriesWithFindingsAndScrolls(t *testing.T) {
	var tries []queue.Try
	for i := range 25 {
		tries = append(tries, queue.Try{Code: llm.ReasonCutOff, Worker: "w1", Model: "m1", Steps: i + 1, Detail: "cut off"})
	}
	job := queue.Job{
		Name:      "rev-fail",
		Kind:      "review",
		Phase:     queue.Failed,
		Reason:    "cut off",
		Diagnosis: "Answer hit output limit after 3 tries.",
		NextStep:  "Shorten brief and retry.",
		Tries:     tries,
		Sessions: []queue.Session{{
			Number: 1,
			Model:  "m1",
			Findings: []queue.Finding{{
				ID: "1.1", Number: 1, Severity: session.High, Title: "Bug", File: "a.go", Line: 10, Details: "bad",
			}},
		}},
	}
	st := State{
		View:      ViewJob,
		OpenedJob: "rev-fail",
		Width:     80,
		Height:    24,
		Snapshot:  watch.Snapshot{Role: watch.Hub, Jobs: []queue.Job{job}},
	}
	// Failed job with findings must still expose Tries/Diagnosis in the detail.
	detail := strings.Join(buildFindingDetail(allFindings(job)[0], job, palette{}, 80), "\n")
	if !strings.Contains(detail, "Tries") || !strings.Contains(detail, "Answer hit output limit") {
		t.Fatalf("failed review with findings hid failure diagnosis/tries:\n%s", detail)
	}
	// Failed job without findings and 25 tries must be scrollable (maxJobScroll > 0).
	noFindings := job
	noFindings.Sessions = nil
	if got := st.maxJobScroll(noFindings, nil, nil); got <= 0 {
		t.Fatalf("maxJobScroll for failed job with 25 tries = %d, want > 0", got)
	}
}

func TestSec8UIInspectSetupReloadsConfig(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	cfgPath := filepath.Join(dir, "config.json")
	oldLlama := filepath.Join(stateDir, "llama")
	newLlama := filepath.Join(stateDir, "llama", setup.Version)
	if err := os.MkdirAll(newLlama, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(newLlama, "llama-server"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(newLlama, ".sparequeue-release"), []byte("sha"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Config file on disk was updated by setup to point to newLlama, while in-memory Watch.Config is stale.
	raw := fmt.Sprintf(`{"worker":{"name":"w1","pool_only":true,"llama_folder":%q,"model_folder":%q}}`, newLlama, filepath.Join(stateDir, "models"))
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	local := Local{
		Paths: config.Paths{State: stateDir, Config: cfgPath},
		Watch: &watch.Source{Config: &config.Config{Worker: &config.Worker{Name: "w1", PoolOnly: true, LlamaFolder: oldLlama}}},
	}
	plan := local.InspectSetup(t.Context())
	if plan.NeedsLlama {
		t.Fatalf("InspectSetup used stale config and still reported NeedsLlama=true: %+v", plan)
	}
	_ = context.Background
	_ = bytes.Buffer{}
}
