package main

import (
	"bytes"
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
	"github.com/ostermayer/sparequeue/internal/tray"
)

func TestHistoryCommandArgsAndHubFlow(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "cfg"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(home, "run"))

	paths, err := config.DefaultPaths()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := addRole(paths, "hub"); err != nil {
		t.Fatal(err)
	}
	store, err := queue.Open(paths.State)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-3 * 24 * time.Hour)
	store.Now = func() time.Time { return base }
	task, err := kind.Load("", "task")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), queue.New{Name: "old-job", Kind: task, Brief: []byte("brief")}); err != nil {
		t.Fatal(err)
	}
	claim, err := store.ClaimNext("model-a")
	if err != nil || claim == nil {
		t.Fatalf("claim: %v %v", claim, err)
	}
	call := llm.ToolCall{ID: "1", Type: "function", Function: llm.Function{Name: "finish", Arguments: "{}"}}
	_ = claim.Log.Append(session.Event{Answer: &session.Answer{Message: llm.Message{Role: llm.Assistant, ToolCalls: []llm.ToolCall{call}}}})
	_ = claim.Log.Append(session.Event{Result: &session.Result{CallID: "1", Text: "ok", Finish: &session.Finish{Text: "done"}}})
	_ = claim.Log.Append(session.Event{End: &session.End{}})
	_, _ = claim.SettleOutcome(queue.Outcome{MaxRetries: 3})
	_ = claim.Close()
	_ = store.MarkText("old-job", queue.Good, "")

	runCmd := func(args ...string) (int, string) {
		var out bytes.Buffer
		return run(t.Context(), args, &out, &out), out.String()
	}

	// sq show --json must NOT mark seen; sq show marks seen.
	if code, out := runCmd("show", "--json", "old-job"); code != 0 || !strings.Contains(out, `"old-job"`) {
		t.Fatalf("show --json: code=%d out=%s", code, out)
	}
	if job, err := store.Get("old-job"); err != nil || job.Seen {
		t.Fatalf("show --json wrongly marked seen: %+v %v", job, err)
	}
	if code, out := runCmd("show", "old-job"); code != 0 || !strings.Contains(out, "done") {
		t.Fatalf("show: code=%d out=%s", code, out)
	}
	if job, err := store.Get("old-job"); err != nil || !job.Seen {
		t.Fatalf("show did not mark seen: %+v %v", job, err)
	}

	// sq history shows settings and ended count.
	if code, out := runCmd("history"); code != 0 || !strings.Contains(out, "Keep:   7d") || !strings.Contains(out, "1 job (0 unopened)") {
		t.Fatalf("history: code=%d out=%s", code, out)
	}

	// Tightening keep to 1d would clear old-job (3d old), so non-interactive requires --yes.
	if code, out := runCmd("history", "keep", "1d"); code == 0 || !strings.Contains(out, "--yes") {
		t.Fatalf("history keep 1d without --yes should fail: code=%d out=%s", code, out)
	}
	if code, out := runCmd("history", "keep", "1d", "--yes"); code != 0 || !strings.Contains(out, "keep 1d") {
		t.Fatalf("history keep 1d --yes: code=%d out=%s", code, out)
	}
	if code, out := runCmd("history", "limit", "1GB", "--yes"); code != 0 || !strings.Contains(out, "limit 1 GB") {
		t.Fatalf("history limit 1GB --yes: code=%d out=%s", code, out)
	}

	// sq history clear without --yes fails non-interactively; --yes clears and preserves model counts.
	if code, out := runCmd("history", "clear"); code == 0 || !strings.Contains(out, "--yes") {
		t.Fatalf("history clear without --yes: code=%d out=%s", code, out)
	}
	if code, out := runCmd("history", "clear", "--yes"); code != 0 || !strings.Contains(out, "Cleared 1 ended job") {
		t.Fatalf("history clear --yes: code=%d out=%s", code, out)
	}
	if counts, err := history.LoadCounts(paths.State); err != nil || len(counts) != 1 || counts[0].Good != 1 {
		t.Fatalf("archived counts lost: %+v %v", counts, err)
	}
	if code, out := runCmd("history", "clear", "--all", "--yes"); code != 0 || !strings.Contains(out, "reset archived model counts") {
		t.Fatalf("history clear --all --yes: code=%d out=%s", code, out)
	}
	if counts, err := history.LoadCounts(paths.State); err != nil || len(counts) != 0 {
		t.Fatalf("archived counts not reset: %+v %v", counts, err)
	}

	// Damaged settings file produces error instead of silent defaults.
	if err := os.WriteFile(filepath.Join(paths.State, "history-settings.json"), []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out := runCmd("history"); code == 0 || !strings.Contains(out, "history settings error") {
		t.Fatalf("damaged settings should error: code=%d out=%s", code, out)
	}
	_ = os.Remove(filepath.Join(paths.State, "history-settings.json"))

	// sq list uses plain words and omits empty MODEL table; sq show uses local time without raw UTC nanoseconds.
	if code, out := runCmd("list"); code != 0 || strings.Contains(out, "running=") || strings.Contains(out, "MODEL\t") || !strings.Contains(out, "Hub stopped.") {
		t.Fatalf("list output unexpected: code=%d out=\n%s", code, out)
	}
	_ = store.Add(t.Context(), queue.New{Name: "time-check", Kind: task, Brief: []byte("b")})
	if code, out := runCmd("show", "time-check"); code != 0 || strings.Contains(out, "+0000 UTC") {
		t.Fatalf("show printed raw UTC timestamp: code=%d out=\n%s", code, out)
	}
}

func TestTrayHistoryActionsAndConfirm(t *testing.T) {
	dir := t.TempDir()
	p := config.Paths{Run: dir, State: dir}
	store, err := queue.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-3 * 24 * time.Hour)
	store.Now = func() time.Time { return old }
	task, _ := kind.Load("", "task")
	_ = store.Add(t.Context(), queue.New{Name: "tray-old", Kind: task, Brief: []byte("b")})
	claim, _ := store.ClaimNext("m1")
	call := llm.ToolCall{ID: "1", Type: "function", Function: llm.Function{Name: "finish", Arguments: "{}"}}
	_ = claim.Log.Append(session.Event{Answer: &session.Answer{Message: llm.Message{Role: llm.Assistant, ToolCalls: []llm.ToolCall{call}}}})
	_ = claim.Log.Append(session.Event{Result: &session.Result{CallID: "1", Text: "ok", Finish: &session.Finish{Text: "done"}}})
	_ = claim.Log.Append(session.Event{End: &session.End{}})
	_, _ = claim.SettleOutcome(queue.Outcome{MaxRetries: 3})
	_ = claim.Close()

	c := iconController{paths: p, cfg: &config.Config{Hub: &config.Hub{}}}
	v := c.view(t.Context(), true)
	if !v.History.Enabled || v.History.Count != 1 {
		t.Fatalf("unexpected tray history view: %+v", v.History)
	}
	// Choosing 1d when 1 job would prune asks confirmation first.
	if err := c.perform(t.Context(), tray.Item{Action: "history_keep", Value: "1d"}); err != nil {
		t.Fatal(err)
	}
	v = c.view(t.Context(), true)
	if !strings.Contains(v.Confirm, "This will clear 1 job now.") {
		t.Fatalf("expected confirmation in tray, got %q", v.Confirm)
	}
	if err := c.perform(t.Context(), tray.Item{Action: "confirm", Value: v.ConfirmKey}); err != nil {
		t.Fatal(err)
	}
	if got, err := history.LoadSettings(dir, config.History{}); err != nil || got.KeepDays != 1 {
		t.Fatalf("saved settings = %+v, err=%v", got, err)
	}
	// Clear Now asks and clears on confirm.
	if err := c.perform(t.Context(), tray.Item{Action: "history_clear"}); err != nil {
		t.Fatal(err)
	}
	v = c.view(t.Context(), true)
	if !strings.Contains(v.Confirm, "Clear 1 job") {
		t.Fatalf("expected Clear Now confirm, got %q", v.Confirm)
	}
	if err := c.perform(t.Context(), tray.Item{Action: "confirm", Value: v.ConfirmKey}); err != nil {
		t.Fatal(err)
	}
	if sum, err := store.HistorySummary(config.History{}); err != nil || sum.Count != 0 {
		t.Fatalf("job not cleared: %+v %v", sum, err)
	}
}
