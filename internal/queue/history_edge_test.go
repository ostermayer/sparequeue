package queue

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
)

func TestHistoryRecoverCleansOrphanedRemovedFolders(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	store, _ := newClockStore(t, base)

	finishTaskJob(t, store, "live-done", "m1", "keep done", "")
	addTaskJob(t, store, "live-wait", "keep waiting")

	// Simulate an interrupted clear leaving an unlocked .removed-* folder with a read-only subdir.
	orphan := filepath.Join(store.folder, ".removed-crashed")
	nested := filepath.Join(orphan, "job", "tree")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "a.txt"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(nested, 0o500); err != nil {
		t.Fatal(err)
	}

	// An actively locked .removed-* folder must not be touched during Recover.
	active := filepath.Join(store.folder, ".removed-active")
	if err := os.MkdirAll(active, 0o700); err != nil {
		t.Fatal(err)
	}
	busyLock, err := files.Lock(filepath.Join(active, ".busy"))
	if err != nil {
		t.Fatal(err)
	}
	defer busyLock.Close()

	if err := store.Recover(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(orphan); !os.IsNotExist(err) {
		t.Fatalf("orphaned .removed-crashed was not cleaned: %v", err)
	}
	if _, err := os.Lstat(active); err != nil {
		t.Fatalf("active locked .removed-active should remain: %v", err)
	}
	for _, live := range []string{"live-wait", "live-done"} {
		if _, err := store.Get(live); err != nil {
			t.Fatalf("live job %s harmed by Recover: %v", live, err)
		}
	}
	if jobs, err := store.List(); err != nil || len(jobs) != 2 {
		t.Fatalf("List after Recover = %+v, err=%v", jobs, err)
	}
}

func TestHistoryRetryResetsStateAndPreventsClear(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	store, now := newClockStore(t, base)

	finishTaskJob(t, store, "retried-job", "m1", "first-try", "")
	if err := store.MarkSeen("retried-job"); err != nil {
		t.Fatal(err)
	}
	if before, err := store.Get("retried-job"); err != nil || before.Ended.IsZero() || !before.Seen {
		t.Fatalf("before Retry = %+v, err=%v", before, err)
	}

	if err := store.Retry("retried-job"); err != nil {
		t.Fatal(err)
	}
	if after, err := store.Get("retried-job"); err != nil || after.Phase != Waiting || !after.Ended.IsZero() || after.Seen {
		t.Fatalf("after Retry = %+v, err=%v", after, err)
	}

	// Simulate clearEnded running for a job that was retried right after endedItems scanned it.
	if ok, nbytes, err := store.clearEnded("retried-job"); err != nil || ok || nbytes != 0 {
		t.Fatalf("clearEnded on retried job = (%t, %d, %v), want (false, 0, nil)", ok, nbytes, err)
	}

	*now = base.Add(30 * 24 * time.Hour)
	if cleared, err := store.PruneHistory(config.History{KeepDays: 1, LimitBytes: 1}); err != nil || len(cleared) != 0 {
		t.Fatalf("PruneHistory cleared retried job: %+v, err=%v", cleared, err)
	}
	if cleared, err := store.ClearHistory(false); err != nil || len(cleared) != 0 {
		t.Fatalf("ClearHistory cleared retried job: %+v, err=%v", cleared, err)
	}
	if _, err := store.Get("retried-job"); err != nil {
		t.Fatalf("retried-job missing: %v", err)
	}
}

func TestHistorySymlinksIgnoredAndOutsideTargetsPreserved(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	store, now := newClockStore(t, base)

	outside := t.TempDir()
	outsideData := bytes.Repeat([]byte("outside-secret-data\n"), 4096)
	outsideFile := filepath.Join(outside, "target.txt")
	outsideSub := filepath.Join(outside, "subdir")
	outsideNested := filepath.Join(outsideSub, "keep.txt")
	if err := os.Mkdir(outsideSub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outsideFile, outsideData, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outsideNested, []byte("stay intact"), 0o600); err != nil {
		t.Fatal(err)
	}

	addLinks := func(name string) {
		finishTaskJob(t, store, name, "m1", "ok", "")
		if err := os.Symlink(outsideFile, store.path(name, "escape-file")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideSub, store.path(name, "escape-dir")); err != nil {
			t.Fatal(err)
		}
	}

	addLinks("link-prune")
	if got := safeDirBytes(store.path("link-prune")); got >= int64(len(outsideData)) {
		t.Fatalf("safeDirBytes followed symlink: got %d >= %d", got, len(outsideData))
	}
	*now = base.Add(8 * 24 * time.Hour)
	if cleared, err := store.PruneHistory(config.History{KeepDays: 7, LimitBytes: config.HistoryLimitOff}); err != nil || len(cleared) != 1 {
		t.Fatalf("PruneHistory = %+v, err=%v", cleared, err)
	}

	addLinks("link-clear")
	if cleared, err := store.ClearHistory(false); err != nil || len(cleared) != 1 {
		t.Fatalf("ClearHistory = %+v, err=%v", cleared, err)
	}

	if got, err := os.ReadFile(outsideFile); err != nil || !bytes.Equal(got, outsideData) {
		t.Fatalf("outside target file was modified or deleted: err=%v len=%d", err, len(got))
	}
	if got, err := os.ReadFile(outsideNested); err != nil || string(got) != "stay intact" {
		t.Fatalf("outside target dir file was modified or deleted: %q, err=%v", got, err)
	}
}

func TestHistoryClockJumpsBackwardAndForward(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	store, now := newClockStore(t, base)

	finishTaskJob(t, store, "clock-job", "m1", "ok", "")

	*now = base.Add(-10 * 24 * time.Hour)
	if cleared, err := store.PruneHistory(config.History{KeepDays: 1, LimitBytes: config.HistoryLimitOff}); err != nil || len(cleared) != 0 {
		t.Fatalf("backward clock jump cleared %+v, err=%v", cleared, err)
	}
	*now = base.Add(7*24*time.Hour - time.Minute)
	if cleared, err := store.PruneHistory(config.History{KeepDays: 7, LimitBytes: config.HistoryLimitOff}); err != nil || len(cleared) != 0 {
		t.Fatalf("before expiry cleared %+v, err=%v", cleared, err)
	}
	*now = base.Add(7 * 24 * time.Hour)
	if cleared, err := store.PruneHistory(config.History{KeepDays: 7, LimitBytes: config.HistoryLimitOff}); err != nil || len(cleared) != 1 || cleared[0].Reason != "age" {
		t.Fatalf("forward jump = %+v, err=%v", cleared, err)
	}
}

func TestHistoryThousandJobsPerformance(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	store, now := newClockStore(t, base)

	jobJSON, err := json.Marshal(record{Kind: taskKind, Added: base.Add(-10 * 24 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	const totalJobs, agedJobs = 1000, 150
	for i := range totalJobs {
		dir := store.path(fmt.Sprintf("job-%04d", i))
		ended := base.Add(-time.Duration(i%5) * 24 * time.Hour)
		if i < agedJobs {
			ended = base.Add(-time.Duration(8+i%3) * 24 * time.Hour)
		}
		stateJSON, _ := json.Marshal(progress{Phase: Done, Ended: ended})
		if err := os.MkdirAll(filepath.Join(dir, "sessions"), 0o700); err != nil {
			t.Fatal(err)
		}
		for name, data := range map[string][]byte{"job.json": jobJSON, "state.json": stateJSON, "brief.md": []byte("brief")} {
			if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if i%2 == 0 {
			if err := os.WriteFile(filepath.Join(dir, "seen"), []byte("2026-12-20T12:00:00Z\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}

	*now = base
	start := time.Now()
	sum, err := store.HistorySummary(config.History{})
	if err != nil || sum.Count != totalJobs || sum.Unseen != totalJobs/2 || sum.Bytes <= 0 {
		t.Fatalf("HistorySummary = %+v, err=%v", sum, err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("HistorySummary on %d jobs was too slow: %v", totalJobs, elapsed)
	}

	start = time.Now()
	cleared, err := store.PruneHistory(config.History{KeepDays: 7, LimitBytes: config.HistoryLimitOff})
	if err != nil || len(cleared) != agedJobs {
		t.Fatalf("PruneHistory cleared %d (want %d), err=%v", len(cleared), agedJobs, err)
	}
	if elapsed := time.Since(start); elapsed > 15*time.Second {
		t.Fatalf("PruneHistory on %d jobs was too slow: %v", totalJobs, elapsed)
	}
	if after, err := store.HistorySummary(config.History{}); err != nil || after.Count != totalJobs-agedJobs {
		t.Fatalf("after prune summary = %+v, err=%v", after, err)
	}
}

func TestHistoryHostileNamesAndText(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	store, _ := newClockStore(t, base)

	hostileModel := "../../etc/passwd\x1b[31m\n\r\t\u202e\"quoted\""
	hostileResult := "result \x1b[2J\x00\u202e secret-payload-xyz"
	finishTaskJob(t, store, "hostile-text", hostileModel, hostileResult, "")
	if err := store.MarkText("hostile-text", Good, "note\x1b[0m"); err != nil {
		t.Fatal(err)
	}

	for _, bad := range []string{"../escape", "bad name", ".hidden", "UPPER"} {
		if err := store.MarkSeen(bad); err == nil {
			t.Errorf("MarkSeen(%q) unexpectedly succeeded", bad)
		}
	}
	if err := os.Mkdir(filepath.Join(store.folder, "INVALID_DIR"), 0o700); err != nil {
		t.Fatal(err)
	}
	if sum, err := store.HistorySummary(config.History{}); err != nil || sum.Count != 1 {
		t.Fatalf("HistorySummary with invalid dir = %+v, err=%v", sum, err)
	}

	if cleared, err := store.ClearHistory(false); err != nil || len(cleared) != 1 || cleared[0].Name != "hostile-text" {
		t.Fatalf("ClearHistory = %+v, err=%v", cleared, err)
	}
	counts, err := store.ModelCounts(nil)
	if err != nil || len(counts) != 1 || counts[0].Model != hostileModel || counts[0].Jobs != 1 || counts[0].Good != 1 {
		t.Fatalf("ModelCounts with hostile model = %+v, err=%v", counts, err)
	}
	raw, err := os.ReadFile(filepath.Join(store.StateDir(), "model-counts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "hostile-text") || strings.Contains(string(raw), "secret-payload-xyz") {
		t.Fatalf("model-counts.json leaked job name or result text: %s", raw)
	}
}
