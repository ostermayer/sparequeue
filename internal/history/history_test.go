package history

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
)

func TestSettingsAndArchivedCounts(t *testing.T) {
	dir := t.TempDir()
	got, err := LoadSettings(dir, config.History{})
	if err != nil || got.EffectiveKeepDays() != 7 || got.EffectiveLimitBytes() != 5_000_000_000 {
		t.Fatalf("default LoadSettings: %+v %v", got, err)
	}
	want := config.History{KeepDays: 30, LimitBytes: config.HistoryLimitOff}
	if err := SaveSettings(dir, want); err != nil {
		t.Fatal(err)
	}
	got, err = LoadSettings(dir, config.History{})
	if err != nil || got != want {
		t.Fatalf("saved LoadSettings: %+v %v", got, err)
	}

	if err := AddCounts(dir, []ModelCount{{Model: "m1", Jobs: 1, Real: 2, Wrong: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := AddCounts(dir, []ModelCount{{Model: "m1", Jobs: 2, Real: 1, Good: 1}, {Model: "m2", Jobs: 1, Bad: 1}}); err != nil {
		t.Fatal(err)
	}
	counts, err := LoadCounts(dir)
	if err != nil || len(counts) != 2 || counts[0].Jobs != 3 || counts[0].Real != 3 || counts[0].Wrong != 1 || counts[0].Good != 1 || counts[1].Bad != 1 {
		t.Fatalf("counts=%+v err=%v", counts, err)
	}
	if err := ResetCounts(dir); err != nil {
		t.Fatal(err)
	}
	counts, err = LoadCounts(dir)
	if err != nil || len(counts) != 0 {
		t.Fatalf("after reset: %+v %v", counts, err)
	}
}

func TestWorkerHistoryPruneClockJumpAndHostileNames(t *testing.T) {
	dir := t.TempDir()
	ws, err := OpenWorker(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ws.Now = func() time.Time { return now }

	if err := ws.Record(WorkerJob{
		Name: "job-\x1b[31mone", Kind: "review", Model: "m\n1",
		Started: now.Add(-time.Minute), Ended: now, DurationMS: 60_000, Outcome: OutcomeEnded,
	}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(3 * 24 * time.Hour)
	if err := ws.Record(WorkerJob{
		Name: "job-two", Kind: "task", Model: "m2",
		Started: now.Add(-time.Second), Ended: now, DurationMS: 1_000, Outcome: OutcomeInterrupted,
	}); err != nil {
		t.Fatal(err)
	}

	// Hostile escape sequences must be stripped and newest appears first.
	list, err := ws.List()
	if err != nil || len(list) != 2 || list[0].Name != "job-two" || strings.Contains(list[1].Name, "\x1b") || strings.Contains(list[1].Model, "\n") {
		t.Fatalf("list=%+v err=%v", list, err)
	}

	// Clock jump backward must not drop jobs by age.
	now = now.Add(-10 * 24 * time.Hour)
	removed, err := ws.Prune(config.History{KeepDays: 1})
	if err != nil || removed != 0 {
		t.Fatalf("backward clock jump dropped %d entries (err=%v)", removed, err)
	}

	// Clock jump forward past 7d clears only job-one (aged 8d), keeps job-two (aged 5d).
	now = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	removed, err = ws.Prune(config.History{KeepDays: 7})
	if err != nil || removed != 1 {
		t.Fatalf("removed=%d err=%v", removed, err)
	}
	list, _ = ws.List()
	if len(list) != 1 || list[0].Name != "job-two" {
		t.Fatalf("expected only job-two, got %+v", list)
	}

	// Verify file has private 0600 permissions and Clear removes everything.
	info, err := os.Stat(filepath.Join(dir, workerHistoryFile))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode=%v err=%v", info, err)
	}
	cleared, err := ws.Clear()
	if err != nil || cleared != 1 {
		t.Fatalf("cleared=%d err=%v", cleared, err)
	}
}
