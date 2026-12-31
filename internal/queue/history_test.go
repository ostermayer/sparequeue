package queue

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/kind"
)

var taskKind, _ = kind.Load("", "task")

func newClockStore(t *testing.T, start time.Time) (*Store, *time.Time) {
	t.Helper()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := start
	store.Now = func() time.Time { return now }
	return store, &now
}

func addTaskJob(t *testing.T, store *Store, name, brief string) {
	t.Helper()
	if err := store.Add(t.Context(), New{Name: name, Kind: taskKind, Brief: []byte(brief)}); err != nil {
		t.Fatal(err)
	}
}

func finishTaskJob(t *testing.T, store *Store, name, model, result, failReason string) {
	t.Helper()
	if err := store.Add(t.Context(), New{Name: name, Kind: taskKind, Brief: []byte("Task brief."), Model: model}); err != nil {
		t.Fatal(err)
	}
	claim := take(t, store, model)
	if claim.Name != name {
		t.Fatalf("claimed %q, want %q", claim.Name, name)
	}
	if failReason != "" {
		end(t, claim, failReason)
		return
	}
	for _, ev := range finishWith(result) {
		if err := claim.Log.Append(ev); err != nil {
			t.Fatal(err)
		}
	}
	_, serr := claim.SettleOutcome(Outcome{MaxRetries: 3})
	if err := errors.Join(serr, claim.Close()); err != nil {
		t.Fatal(err)
	}
}

func TestHistoryRollingAgeAndSpaceLimits(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	store, now := newClockStore(t, base)

	finishTaskJob(t, store, "day0", "m1", "ok0", "")
	*now = base.Add(2 * 24 * time.Hour)
	finishTaskJob(t, store, "day2", "m1", "ok2", "")
	*now = base.Add(5 * 24 * time.Hour)
	finishTaskJob(t, store, "day5", "m1", strings.Repeat("x", 16<<10), "")
	*now = base.Add(6 * 24 * time.Hour)
	finishTaskJob(t, store, "day6", "m1", strings.Repeat("y", 16<<10), "")

	// Rolling 7d age limit: at day 7 + 1s only day0 clears (not a weekday wipe of day2/day5/day6).
	*now = base.Add(7*24*time.Hour + time.Second)
	cleared, err := store.PruneHistory(config.History{KeepDays: 7, LimitBytes: config.HistoryLimitOff})
	if err != nil || len(cleared) != 1 || cleared[0].Name != "day0" || cleared[0].Reason != "age" || cleared[0].Bytes <= 0 {
		t.Fatalf("day7 prune = %+v, err=%v", cleared, err)
	}
	for _, keep := range []string{"day2", "day5", "day6"} {
		if _, err := store.Get(keep); err != nil {
			t.Fatalf("%s was wrongly cleared: %v", keep, err)
		}
	}

	// Forever + limit off clears nothing even far in the future.
	*now = base.Add(9*24*time.Hour + time.Second)
	cleared, err = store.PruneHistory(config.History{KeepDays: config.HistoryForever, LimitBytes: config.HistoryLimitOff})
	if err != nil || len(cleared) != 0 {
		t.Fatalf("forever/off cleared %+v, err=%v", cleared, err)
	}

	// Whichever comes first: day2 clears by age (7d), and a tight space limit clears day5 (oldest remaining) while keeping day6.
	day6Size := safeDirBytes(store.path("day6"))
	cleared, err = store.PruneHistory(config.History{KeepDays: 7, LimitBytes: day6Size + 100})
	if err != nil || len(cleared) != 2 || cleared[0].Name != "day2" || cleared[0].Reason != "age" || cleared[1].Name != "day5" || cleared[1].Reason != "limit" {
		t.Fatalf("combined prune = %+v, err=%v", cleared, err)
	}
	if _, err := store.Get("day6"); err != nil {
		t.Fatalf("newest job day6 should remain: %v", err)
	}
	if sum, err := store.HistorySummary(config.History{}); err != nil || sum.Count != 1 {
		t.Fatalf("summary = %+v, err=%v", sum, err)
	}
}

func TestHistoryNeverClearsWaitingRunningPausedOrLocked(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	store, now := newClockStore(t, base)

	finishTaskJob(t, store, "done-job", "m1", "answer", "")
	finishTaskJob(t, store, "fail-job", "m1", "", "stopped")
	finishTaskJob(t, store, "locked-ended", "m1", "held", "")
	if err := store.Add(t.Context(), New{Name: "wait-job", Kind: taskKind, Brief: []byte("waiting"), Model: "m-wait"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), New{Name: "run-job", Kind: taskKind, Brief: []byte("run"), Model: "m-run"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), New{Name: "pause-job", Kind: taskKind, Brief: []byte("pause"), Model: "m-pause"}); err != nil {
		t.Fatal(err)
	}

	runClaim := take(t, store, "m-run")
	defer runClaim.Close()
	if runClaim.Name != "run-job" {
		t.Fatalf("runClaim = %q, want run-job", runClaim.Name)
	}

	pauseClaim := take(t, store, "m-pause")
	if pauseClaim.Name != "pause-job" {
		t.Fatalf("pauseClaim = %q, want pause-job", pauseClaim.Name)
	}
	report(t, pauseClaim)
	if err := errors.Join(pauseClaim.Pause("worker-1", "m-pause", 1), pauseClaim.Close()); err != nil {
		t.Fatal(err)
	}

	endedLock, err := store.lock("locked-ended")
	if err != nil {
		t.Fatal(err)
	}
	defer endedLock.Close()

	*now = base.Add(30 * 24 * time.Hour)
	cleared, err := store.PruneHistory(config.History{KeepDays: 1, LimitBytes: 1})
	if err != nil || len(cleared) != 2 {
		t.Fatalf("expected only done-job and fail-job cleared, got %+v, err=%v", cleared, err)
	}
	for _, kept := range []string{"wait-job", "run-job", "pause-job", "locked-ended"} {
		if _, err := store.Get(kept); err != nil {
			t.Fatalf("%s must stay after PruneHistory: %v", kept, err)
		}
	}

	// ClearHistory must also leave waiting, running, paused, and locked jobs untouched.
	finishTaskJob(t, store, "done-two", "m-done", "ok", "")
	cleared, err = store.ClearHistory(false)
	if err != nil || len(cleared) != 1 || cleared[0].Name != "done-two" || cleared[0].Reason != "clear" {
		t.Fatalf("ClearHistory = %+v, err=%v", cleared, err)
	}
	for _, kept := range []string{"wait-job", "run-job", "pause-job", "locked-ended"} {
		if _, err := store.Get(kept); err != nil {
			t.Fatalf("%s must stay after ClearHistory: %v", kept, err)
		}
	}

	// Once unlocked, locked-ended clears cleanly.
	_ = endedLock.Close()
	cleared, err = store.ClearHistory(false)
	if err != nil || len(cleared) != 1 || cleared[0].Name != "locked-ended" {
		t.Fatalf("after unlock ClearHistory = %+v, err=%v", cleared, err)
	}
}

func TestHistoryMarkSeenAndClearsTomorrow(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	store, _ := newClockStore(t, base)

	finishTaskJob(t, store, "done-one", "m1", "ok", "")
	finishTaskJob(t, store, "fail-one", "m1", "", "limit")
	addTaskJob(t, store, "wait-one", "pending")

	sum, err := store.HistorySummary(config.History{})
	if err != nil || sum.Count != 2 || sum.Unseen != 2 {
		t.Fatalf("before MarkSeen summary = %+v, err=%v", sum, err)
	}
	job, _ := store.Get("done-one")
	failJob, _ := store.Get("fail-one")
	waitJob, _ := store.Get("wait-one")
	def := config.History{}

	checks := []struct {
		label string
		got   bool
		want  bool
	}{
		{"waiting", ClearsTomorrow(waitJob, def, base.Add(6*24*time.Hour+time.Hour)), false},
		{"zero ended", ClearsTomorrow(Job{Phase: Done}, def, base.Add(6*24*time.Hour+time.Hour)), false},
		{"24h+1s left", ClearsTomorrow(job, def, base.Add(6*24*time.Hour-time.Second)), false},
		{"exact 24h left", ClearsTomorrow(job, def, base.Add(6*24*time.Hour)), true},
		{"12h left done", ClearsTomorrow(job, def, base.Add(6*24*time.Hour+12*time.Hour)), true},
		{"12h left failed", ClearsTomorrow(failJob, def, base.Add(6*24*time.Hour+12*time.Hour)), true},
		{"already expired", ClearsTomorrow(job, def, base.Add(7*24*time.Hour)), false},
		{"keep forever", ClearsTomorrow(job, config.History{KeepDays: config.HistoryForever}, base.Add(6*24*time.Hour+12*time.Hour)), false},
	}
	for _, tc := range checks {
		if tc.got != tc.want {
			t.Errorf("ClearsTomorrow(%s) = %t, want %t", tc.label, tc.got, tc.want)
		}
	}

	if err := store.MarkSeen("done-one"); err != nil {
		t.Fatal(err)
	}
	job, _ = store.Get("done-one")
	if !job.Seen || ClearsTomorrow(job, def, base.Add(6*24*time.Hour+12*time.Hour)) {
		t.Fatalf("seen job should have Seen=true and ClearsTomorrow=false: %+v", job)
	}
	sum, err = store.HistorySummary(def)
	if err != nil || sum.Count != 2 || sum.Unseen != 1 {
		t.Fatalf("after MarkSeen summary = %+v, err=%v", sum, err)
	}
}

func TestHistoryArchivedModelCounts(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	store, _ := newClockStore(t, base)
	repo := testRepo(t)

	if err := store.Add(t.Context(), New{Name: "secret-review", Kind: review, Repo: repo, Revision: "HEAD", Brief: []byte("Secret review brief.")}); err != nil {
		t.Fatal(err)
	}
	rc := take(t, store, "model-r")
	for range 3 {
		report(t, rc)
	}
	if err := errors.Join(store.Mark("secret-review", "1.1", Real, "yes"), store.Mark("secret-review", "1.2", Wrong, "no")); err != nil {
		t.Fatal(err)
	}
	end(t, rc, "")

	finishTaskJob(t, store, "secret-good", "model-t", "confidential-output-good", "")
	finishTaskJob(t, store, "secret-bad", "model-t", "confidential-output-bad", "")
	if err := errors.Join(store.MarkText("secret-good", Good, "great"), store.MarkText("secret-bad", Bad, "nope")); err != nil {
		t.Fatal(err)
	}

	if _, err := store.ClearHistory(false); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(store.StateDir(), "model-counts.json"))
	if err != nil {
		t.Fatalf("read model-counts.json: %v", err)
	}
	for _, forbidden := range []string{"secret-review", "secret-good", "secret-bad", "main.go", "confidential-output"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("model-counts.json leaked %q:\n%s", forbidden, raw)
		}
	}

	// Add one live marked job on model-r to verify live + archived merge.
	finishTaskJob(t, store, "live-job", "model-r", "live-answer", "")
	if err := store.MarkText("live-job", Good, ""); err != nil {
		t.Fatal(err)
	}
	liveJobs, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	counts, err := store.ModelCounts(liveJobs)
	want := []Count{
		{Model: "model-r", Jobs: 2, Real: 1, Wrong: 1, Good: 1},
		{Model: "model-t", Jobs: 2, Good: 1, Bad: 1},
	}
	if err != nil || len(counts) != len(want) || counts[0] != want[0] || counts[1] != want[1] {
		t.Fatalf("ModelCounts = %+v (err=%v), want %+v", counts, err, want)
	}

	// ClearHistory(true) deletes remaining ended jobs and resets archived model counts.
	if _, err := store.ClearHistory(true); err != nil {
		t.Fatal(err)
	}
	if counts, err := store.ModelCounts(nil); err != nil || len(counts) != 0 {
		t.Fatalf("after ClearHistory(true) ModelCounts = %+v, err=%v", counts, err)
	}
}
