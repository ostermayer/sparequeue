package ui

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/kind"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/session"
	"github.com/ostermayer/sparequeue/internal/watch"
)

type countingHistorySource struct {
	fakeHistoryCtrl
	wouldPrune    int
	summaryCalls  atomic.Int64
	settingsCalls atomic.Int64
	summaryErr    error
	settingsErr   error
	markSeenErr   error
}

func (c *countingHistorySource) LoadHistorySettings(_ context.Context) (config.History, error) {
	c.settingsCalls.Add(1)
	if c.settingsErr != nil {
		return config.History{}, c.settingsErr
	}
	return c.summary.Settings, nil
}

func (c *countingHistorySource) HistorySummary(_ context.Context, _ watch.Role) (queue.HistorySummary, error) {
	c.summaryCalls.Add(1)
	if c.summaryErr != nil {
		return queue.HistorySummary{}, c.summaryErr
	}
	return c.summary, nil
}

func (c *countingHistorySource) WouldPruneHistory(_ context.Context, _ watch.Role, _ config.History) (int, error) {
	return c.wouldPrune, nil
}

func (c *countingHistorySource) MarkSeen(_ string) error {
	return c.markSeenErr
}

func TestHistoryViewOverLimitUnseenBannerAndSettingsError(t *testing.T) {
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)

	// OverLimitUnseen message renders cleanly at 80x24 and 40x20.
	st := State{
		Now: now, View: ViewHistory, Snapshot: watch.Snapshot{Role: watch.Hub, Running: true},
		HistorySummary: queue.HistorySummary{Count: 2, Unseen: 2, Bytes: 8_000_000_000, OverLimitUnseen: 2},
	}
	for _, sz := range [][2]int{{80, 24}, {40, 20}} {
		assertLinesFit(t, Render(st, sz[0], sz[1]), sz[0], sz[1], false)
		assertLinesFit(t, Render(st, sz[0], sz[1]), sz[0], sz[1], true)
	}
	plain := strings.Join(Render(st, 80, 24), "\n")
	want := "Over the limit: 2 new results are kept until you open them or for 24 hours."
	if !strings.Contains(plain, want) {
		t.Fatalf("missing over-limit banner %q:\n%s", want, plain)
	}

	// Broken history-settings.json surfaces an error instead of showing defaults as saved.
	stateDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(stateDir, "history-settings.json"), []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := queue.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	local := Local{Store: store, Paths: config.Paths{State: stateDir}}
	if _, err := local.LoadHistorySettings(t.Context()); err == nil {
		t.Fatal("LoadHistorySettings should fail on damaged file")
	}
	if _, err := local.HistorySummary(t.Context(), watch.Hub); err == nil {
		t.Fatal("HistorySummary should fail on damaged file")
	}

	errState := State{Now: now, Snapshot: watch.Snapshot{Role: watch.Hub, Running: true}}
	errState.Handle(t.Context(), KeyHistory, local)
	if errState.HistoryErr == "" {
		t.Fatal("expected HistoryErr to be populated")
	}
	errView := strings.Join(Render(errState, 80, 24), "\n")
	if !strings.Contains(errView, "History settings error:") || strings.Contains(errView, "Keep        7d") {
		t.Fatalf("expected error instead of defaults in ViewHistory:\n%s", errView)
	}
	errState.View = ViewMain
	mainView := strings.Join(Render(errState, 80, 24), "\n")
	if !strings.Contains(mainView, "History settings error:") {
		t.Fatalf("expected error on ViewMain:\n%s", mainView)
	}
}

func TestHistoryDraftArrowsDoNotSaveAndConfirmDefaultNo(t *testing.T) {
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
	src := &countingHistorySource{
		fakeHistoryCtrl: fakeHistoryCtrl{
			fakeSource: fakeSource{snap: watch.Snapshot{Role: watch.Hub, Running: true}},
			summary: queue.HistorySummary{
				Settings: config.History{KeepDays: config.HistoryForever, LimitBytes: config.HistoryLimitOff},
				Count:    4,
				Bytes:    4_000_000,
			},
		},
		wouldPrune: 3,
	}

	st := State{Now: now, Snapshot: src.snap}
	st.Handle(t.Context(), KeyHistory, src)

	// Stepping forever -> 1d -> 7d with arrows must never save intermediate 1d.
	st.Handle(t.Context(), KeyRight, src) // 1d
	st.Handle(t.Context(), KeyRight, src) // 7d
	if len(src.saved) != 0 || st.HistoryDraft.KeepDays != 7 || st.HistorySettings.KeepDays != config.HistoryForever {
		t.Fatalf("arrows saved prematurely: saved=%v draft=%+v active=%+v", src.saved, st.HistoryDraft, st.HistorySettings)
	}

	// Esc discards draft without saving.
	st.Handle(t.Context(), KeyEsc, src)
	if st.View != ViewMain || st.HistoryDirty || len(src.saved) != 0 {
		t.Fatalf("Esc did not discard draft: view=%v dirty=%t saved=%v", st.View, st.HistoryDirty, src.saved)
	}

	// Re-open, select 1d, press Enter -> asks confirmation with default No.
	st.Handle(t.Context(), KeyHistory, src)
	st.Handle(t.Context(), KeyRight, src) // 1d
	st.Handle(t.Context(), KeyEnter, src)
	if !st.hasConfirm() || st.ConfirmAction != "save_history" || len(src.saved) != 0 {
		t.Fatalf("expected save_history confirmation, got action=%q saved=%v", st.ConfirmAction, src.saved)
	}
	prompt := strings.Join(Render(st, 80, 24), "\n")
	if !strings.Contains(prompt, "This will clear 3 jobs now. Save?  y yes  N no") {
		t.Fatalf("unexpected save confirm prompt:\n%s", prompt)
	}

	// Enter defaults to No and cancels.
	st.Handle(t.Context(), KeyEnter, src)
	if st.hasConfirm() || len(src.saved) != 0 {
		t.Fatalf("Enter should default to No and cancel, saved=%v", src.saved)
	}

	// Only explicit 'y' saves.
	st.Handle(t.Context(), KeyEnter, src)
	st.Handle(t.Context(), KeyYes, src)
	if st.hasConfirm() || len(src.saved) != 1 || src.saved[0].KeepDays != 1 {
		t.Fatalf("expected explicit 'y' to save KeepDays=1, got saved=%v", src.saved)
	}
}

func TestUIRefreshTicksNeverCallHistorySummaryOrWalkExports(t *testing.T) {
	// Part 1: fake counting source verifies 0 HistorySummary calls during run ticks.
	src := &countingHistorySource{
		fakeHistoryCtrl: fakeHistoryCtrl{
			fakeSource: fakeSource{snap: watch.Snapshot{Role: watch.Hub, Running: true}},
		},
	}
	pr, pw := io.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, src, terminal{
			in: pr, out: &out, tick: 15 * time.Millisecond, now: time.Now,
			enter: func() (func(), error) { return func() {}, nil },
			size:  func() (int, int) { return 80, 24 },
		})
	}()

	deadline := time.Now().Add(2 * time.Second)
	for src.settingsCalls.Load() < 4 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if src.settingsCalls.Load() < 4 {
		t.Fatalf("expected at least 4 refresh ticks, got %d", src.settingsCalls.Load())
	}
	if got := src.summaryCalls.Load(); got != 0 {
		t.Fatalf("per-second refresh called HistorySummary %d times, want 0", got)
	}

	// Opening history view calls HistorySummary once.
	_, _ = pw.Write([]byte("h"))
	deadline = time.Now().Add(2 * time.Second)
	for src.summaryCalls.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := src.summaryCalls.Load(); got != 1 {
		t.Fatalf("opening history called HistorySummary %d times, want 1", got)
	}
	cancel()
	_ = pw.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// Part 2: real Local + Store with an ended job verifies 0 export walks across ticks.
	stateDir := t.TempDir()
	store, err := queue.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	task, err := kind.Load("", "task")
	if err != nil {
		t.Fatal(err)
	}
	_ = store.Add(t.Context(), queue.New{Name: "ended-one", Kind: task, Brief: []byte("brief")})
	claim, err := store.ClaimNext("m1")
	if err != nil || claim == nil {
		t.Fatalf("claim: %v %v", claim, err)
	}
	call := llm.ToolCall{ID: "1", Type: "function", Function: llm.Function{Name: "finish", Arguments: "{}"}}
	_ = claim.Log.Append(session.Event{Answer: &session.Answer{Message: llm.Message{Role: llm.Assistant, ToolCalls: []llm.ToolCall{call}}}})
	_ = claim.Log.Append(session.Event{Result: &session.Result{CallID: "1", Text: "ok", Finish: &session.Finish{Text: "done"}}})
	_ = claim.Log.Append(session.Event{End: &session.End{}})
	_, _ = claim.SettleOutcome(queue.Outcome{MaxRetries: 3})
	_ = claim.Close()

	dirsBefore, filesBefore := store.WalkCounts()
	local := Local{
		Watch: &watch.Source{Paths: config.Paths{State: stateDir}, Store: store},
		Store: store,
		Paths: config.Paths{State: stateDir},
	}
	pr2, pw2 := io.Pipe()
	ctx2, cancel2 := context.WithCancel(t.Context())
	done2 := make(chan error, 1)
	frames := make(chan struct{}, 32)
	go func() {
		done2 <- run(ctx2, local, terminal{
			in: pr2, out: frameSignalWriter{ch: frames}, tick: 15 * time.Millisecond, now: time.Now,
			enter: func() (func(), error) { return func() {}, nil },
			size:  func() (int, int) { return 80, 24 },
		})
	}()
	frameDeadline := time.After(5 * time.Second)
	for range 3 {
		select {
		case <-frames:
		case <-frameDeadline:
			cancel2()
			t.Fatal("timed out waiting for UI refresh frames")
		}
	}
	cancel2()
	_ = pw2.Close()
	if err := <-done2; err != nil {
		t.Fatal(err)
	}
	if d, f := store.WalkCounts(); d != dirsBefore || f != filesBefore {
		t.Fatalf("UI refresh walked ended jobs: dirs %d->%d files %d->%d", dirsBefore, d, filesBefore, f)
	}
}

func TestFailedMarkSeenStillOpensJobResult(t *testing.T) {
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
	job := queue.Job{
		Name: "finished-text", Kind: "task", Phase: queue.Done, Ended: now.Add(-time.Minute),
		Sessions: []queue.Session{{Number: 1, Model: "qwen-14b", Ended: true, Text: "Important review answer."}},
	}
	src := &countingHistorySource{
		fakeHistoryCtrl: fakeHistoryCtrl{
			fakeSource: fakeSource{snap: watch.Snapshot{Role: watch.Hub, Running: true, Jobs: []queue.Job{job}}},
		},
		markSeenErr: errors.New("marks.lock busy"),
	}
	st := State{Now: now}
	st.Apply(src.snap)

	st.Handle(t.Context(), KeyEnter, src)
	if st.View != ViewJob || st.OpenedJob != "finished-text" {
		t.Fatalf("failed MarkSeen prevented opening job: view=%v opened=%q", st.View, st.OpenedJob)
	}
	rendered := strings.Join(Render(st, 80, 24), "\n")
	if !strings.Contains(rendered, "Important review answer.") {
		t.Fatalf("job result hidden after MarkSeen failure:\n%s", rendered)
	}
	if !strings.Contains(rendered, "Mark seen failed:") {
		t.Fatalf("expected non-blocking notice for MarkSeen failure:\n%s", rendered)
	}
}
