package hub

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/history"
	"github.com/ostermayer/sparequeue/internal/kind"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/session"
)

var taskKind, _ = kind.Load("", "task")

func addEndedHubJob(t *testing.T, store *queue.Store, name, model, answer string) {
	t.Helper()
	if err := store.Add(t.Context(), queue.New{Name: name, Kind: taskKind, Brief: []byte("brief")}); err != nil {
		t.Fatal(err)
	}
	claim, err := store.ClaimNext(model)
	if err != nil || claim == nil || claim.Name != name {
		t.Fatalf("ClaimNext(%s) = %v, %v", name, claim, err)
	}
	call := llm.ToolCall{Type: "function", Function: llm.Function{Name: "finish", Arguments: "{}"}}
	events := []session.Event{
		{Answer: &session.Answer{Message: llm.Message{Role: llm.Assistant, ToolCalls: []llm.ToolCall{call}}}},
		{Result: &session.Result{Finish: &session.Finish{Text: answer}}},
		{End: &session.End{}},
	}
	for _, ev := range events {
		if err := claim.Log.Append(ev); err != nil {
			t.Fatal(err)
		}
	}
	_, serr := claim.SettleOutcome(queue.Outcome{MaxRetries: 3})
	if err := errors.Join(serr, claim.Close()); err != nil {
		t.Fatal(err)
	}
}

func TestHistoryRunPruneLogsOneLinePerJobAndKeepsLiveJobs(t *testing.T) {
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var now atomic.Pointer[time.Time]
	now.Store(&base)

	h := testHub(t)
	out := &syncBuffer{}
	h.Out = out
	h.Now = func() time.Time { return *now.Load() }
	h.Store.Now = h.Now

	addEndedHubJob(t, h.Store, "old-aged", "model-a", "old")
	t2 := base.Add(2 * 24 * time.Hour)
	now.Store(&t2)
	addEndedHubJob(t, h.Store, "big-limit", "model-a", strings.Repeat("x", 12<<10))
	t4 := base.Add(4 * 24 * time.Hour)
	now.Store(&t4)
	addEndedHubJob(t, h.Store, "fresh-keep", "model-a", "small")

	// Waiting and running jobs must stay untouched.
	if err := h.Store.Add(t.Context(), queue.New{Name: "live-wait", Kind: taskKind, Brief: []byte("wait"), Model: "m-wait"}); err != nil {
		t.Fatal(err)
	}
	if err := h.Store.Add(t.Context(), queue.New{Name: "live-run", Kind: taskKind, Brief: []byte("run"), Model: "m-run"}); err != nil {
		t.Fatal(err)
	}
	runClaim, err := h.Store.ClaimNext("m-run")
	if err != nil || runClaim == nil {
		t.Fatalf("claim live-run: %v, %v", runClaim, err)
	}
	defer runClaim.Close()

	// Size limit fits fresh-keep but not big-limit + fresh-keep.
	freshSummary, err := h.Store.HistorySummary(config.History{})
	if err != nil || freshSummary.Count != 3 {
		t.Fatalf("summary = %+v, err=%v", freshSummary, err)
	}
	if err := history.SaveSettings(h.Paths.State, config.History{KeepDays: 7, LimitBytes: 8 << 10}); err != nil {
		t.Fatal(err)
	}

	t8 := base.Add(8 * 24 * time.Hour)
	now.Store(&t8)
	h.RunHistoryPrune()

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 log lines, got %d:\n%s", len(lines), out.String())
	}
	if lines[0] != "Cleared history job old-aged (age)." || lines[1] != "Cleared history job big-limit (limit)." {
		t.Fatalf("unexpected log lines:\n%s", out.String())
	}
	for _, gone := range []string{"old-aged", "big-limit"} {
		if _, err := h.Store.Get(gone); err == nil {
			t.Fatalf("%s should be removed", gone)
		}
	}
	for _, kept := range []string{"fresh-keep", "live-wait", "live-run"} {
		if _, err := h.Store.Get(kept); err != nil {
			t.Fatalf("%s should remain: %v", kept, err)
		}
	}
}

func TestHistoryWatchEveryPrunesAtStartAndOnTick(t *testing.T) {
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var now atomic.Pointer[time.Time]
	now.Store(&base)

	h := testHub(t)
	out := &syncBuffer{}
	h.Out = out
	h.Now = func() time.Time { return *now.Load() }
	h.Store.Now = h.Now

	addEndedHubJob(t, h.Store, "first-old", "model-a", "one")
	t2 := base.Add(2 * 24 * time.Hour)
	now.Store(&t2)
	addEndedHubJob(t, h.Store, "second-old", "model-a", "two")
	if err := h.Store.Add(t.Context(), queue.New{Name: "still-waiting", Kind: taskKind, Brief: []byte("wait")}); err != nil {
		t.Fatal(err)
	}
	if err := history.SaveSettings(h.Paths.State, config.History{KeepDays: 7, LimitBytes: config.HistoryLimitOff}); err != nil {
		t.Fatal(err)
	}

	// Start with first-old expired (8d old) and second-old still fresh (6d old).
	t8 := base.Add(8 * 24 * time.Hour)
	now.Store(&t8)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.watchHistoryEvery(ctx, 15*time.Millisecond)
	}()

	waitFor(t, "startup prune logs first-old", func() bool {
		return strings.Contains(out.String(), "Cleared history job first-old (age).")
	})
	if _, err := h.Store.Get("second-old"); err != nil {
		t.Fatalf("second-old cleared too early: %v", err)
	}

	// Advance clock so second-old expires on a subsequent periodic tick.
	t10 := base.Add(10 * 24 * time.Hour)
	now.Store(&t10)
	waitFor(t, "tick prune logs second-old", func() bool {
		return strings.Contains(out.String(), "Cleared history job second-old (age).")
	})

	cancel()
	<-done

	if _, err := h.Store.Get("still-waiting"); err != nil {
		t.Fatalf("still-waiting must remain: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 cleared log lines, got %d:\n%s", len(lines), out.String())
	}
	entries, err := os.ReadDir(filepath.Join(h.Paths.State, "jobs"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".removed-") {
			t.Fatalf("leftover removal dir: %s", entry.Name())
		}
	}
}

func TestHistoryRunPruneLogsSettingsErrorAndQuarantinesCorruptCountsOnce(t *testing.T) {
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var now atomic.Pointer[time.Time]
	now.Store(&base)

	h := testHub(t)
	out := &syncBuffer{}
	h.Out = out
	h.Now = func() time.Time { return *now.Load() }
	h.Store.Now = h.Now

	addEndedHubJob(t, h.Store, "old-job", "model-a", "done")
	if err := h.Store.MarkText("old-job", queue.Good, ""); err != nil {
		t.Fatal(err)
	}

	// Broken settings file logs an error instead of returning silently.
	settingsPath := filepath.Join(h.Paths.State, "history-settings.json")
	if err := os.WriteFile(settingsPath, []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	t10 := base.Add(10 * 24 * time.Hour)
	now.Store(&t10)
	h.RunHistoryPrune()
	if !strings.Contains(out.String(), "History settings error:") {
		t.Fatalf("expected settings error log line, got:\n%s", out.String())
	}
	if _, err := h.Store.Get("old-job"); err != nil {
		t.Fatalf("job should remain while settings are unreadable: %v", err)
	}

	// Fix settings, corrupt model-counts.json, run twice -> quarantined and logged once.
	if err := os.Remove(settingsPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.Paths.State, "model-counts.json"), []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.mu.Lock()
	out.buf.Reset()
	out.mu.Unlock()

	h.RunHistoryPrune()
	h.RunHistoryPrune()
	got := out.String()
	if strings.Count(got, "Moved damaged model counts to ") != 1 {
		t.Fatalf("expected exactly one quarantine log line, got:\n%s", got)
	}
	if strings.Count(got, "Cleared history job old-job (age).") != 1 {
		t.Fatalf("expected cleared job log line, got:\n%s", got)
	}
	counts, err := history.LoadCounts(h.Paths.State)
	if err != nil || len(counts) != 1 || counts[0].Good != 1 {
		t.Fatalf("counts after quarantine = %+v, err=%v", counts, err)
	}
}

func TestHubStartsWithDamagedOrphanCounts(t *testing.T) {
	h := testHub(t)
	out := &syncBuffer{}
	h.Out = out
	h.Config.Workers = nil

	// Cut-off counts.json inside .removed-x must not block Hub.Run startup.
	orphan := filepath.Join(h.Paths.State, "jobs", ".removed-x")
	if err := os.MkdirAll(filepath.Join(orphan, "job"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphan, "counts.json"), []byte(`[{"model":"m","jobs":`), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	waitFor(t, "hub started despite damaged orphan counts", func() bool {
		_, err := AskStatus(t.Context(), h.Paths)
		return err == nil
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Hub.Run returned error: %v", err)
	}
	if _, err := os.Lstat(orphan); !os.IsNotExist(err) {
		t.Fatalf(".removed-x was not cleaned: %v", err)
	}
	if !strings.Contains(out.String(), "Moved damaged orphan counts to ") {
		t.Fatalf("expected quarantine log line, got:\n%s", out.String())
	}
	matches, _ := filepath.Glob(filepath.Join(h.Paths.State, "orphan-counts.corrupt-*.json"))
	if len(matches) != 1 {
		t.Fatalf("expected 1 quarantined orphan counts file, got %v", matches)
	}
}
