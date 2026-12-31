package queue

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/history"
)

func TestHistorySpaceLimitProtectsFreshUnseenJob(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	store, now := newClockStore(t, base)

	big := strings.Repeat("a", 16<<10)
	finishTaskJob(t, store, "big-one", "m1", big, "")

	limit := config.History{KeepDays: config.HistoryForever, LimitBytes: 4 << 10}

	// 1) Unopened and < 24h old: protected from space limit.
	*now = base.Add(time.Hour)
	if sum, err := store.HistorySummary(limit); err != nil || sum.OverLimitUnseen != 1 || sum.Count != 1 {
		t.Fatalf("unopened summary = %+v, err=%v", sum, err)
	}
	if n, err := store.CountWouldPrune(limit); err != nil || n != 0 {
		t.Fatalf("CountWouldPrune(unopened) = %d, %v", n, err)
	}
	if cleared, err := store.PruneHistory(limit); err != nil || len(cleared) != 0 {
		t.Fatalf("PruneHistory cleared protected unopened job: %+v, err=%v", cleared, err)
	}
	if _, err := store.Get("big-one"); err != nil {
		t.Fatalf("protected job vanished: %v", err)
	}

	// 2) Once opened, space limit clears it right away.
	if err := store.MarkSeen("big-one"); err != nil {
		t.Fatal(err)
	}
	if sum, err := store.HistorySummary(limit); err != nil || sum.OverLimitUnseen != 0 {
		t.Fatalf("opened summary = %+v, err=%v", sum, err)
	}
	if n, err := store.CountWouldPrune(limit); err != nil || n != 1 {
		t.Fatalf("CountWouldPrune(opened) = %d, %v", n, err)
	}
	if cleared, err := store.PruneHistory(limit); err != nil || len(cleared) != 1 || cleared[0].Name != "big-one" || cleared[0].Reason != "limit" {
		t.Fatalf("PruneHistory(opened) = %+v, err=%v", cleared, err)
	}

	// 3) Unopened job past 24 hours clears under space limit.
	*now = base.Add(2 * time.Hour)
	finishTaskJob(t, store, "big-two", "m1", big, "")
	*now = base.Add(26 * time.Hour)
	if sum, err := store.HistorySummary(limit); err != nil || sum.OverLimitUnseen != 0 {
		t.Fatalf("after-24h summary = %+v, err=%v", sum, err)
	}
	if cleared, err := store.PruneHistory(limit); err != nil || len(cleared) != 1 || cleared[0].Name != "big-two" || cleared[0].Reason != "limit" {
		t.Fatalf("PruneHistory(after 24h) = %+v, err=%v", cleared, err)
	}

	// 4) Clear Now still removes a fresh unopened job immediately.
	*now = base.Add(27 * time.Hour)
	finishTaskJob(t, store, "big-three", "m1", big, "")
	if cleared, err := store.ClearHistory(false); err != nil || len(cleared) != 1 || cleared[0].Name != "big-three" {
		t.Fatalf("ClearHistory(fresh unseen) = %+v, err=%v", cleared, err)
	}
}

func TestHistorySummaryAndPruneDoNotWalkSettledExports(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	store, now := newClockStore(t, base)
	repo := testRepo(t)

	if err := store.Add(t.Context(), New{Name: "exported-job", Kind: review, Repo: repo, Revision: "HEAD", Brief: []byte("brief")}); err != nil {
		t.Fatal(err)
	}
	claim := take(t, store, "m1")
	end(t, claim, "")

	dirsBefore, filesBefore := store.WalkCounts()
	if dirsBefore == 0 || filesBefore == 0 {
		t.Fatalf("expected settle to record size once, got dirs=%d files=%d", dirsBefore, filesBefore)
	}

	*now = base.Add(time.Hour)
	for range 10 {
		sum, err := store.HistorySummary(config.History{})
		if err != nil || sum.Count != 1 || sum.Bytes <= 0 {
			t.Fatalf("HistorySummary = %+v, err=%v", sum, err)
		}
	}
	if _, err := store.CountWouldPrune(config.History{}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PruneHistory(config.History{}); err != nil {
		t.Fatal(err)
	}

	dirsAfter, filesAfter := store.WalkCounts()
	if dirsAfter != dirsBefore || filesAfter != filesBefore {
		t.Fatalf("expected 0 extra walks on settled export: dirs %d->%d, files %d->%d", dirsBefore, dirsAfter, filesBefore, filesAfter)
	}
}

func TestHistoryCorruptCountsQuarantineUnwritableAndCrashRecovery(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	store, now := newClockStore(t, base)

	// 1) Corrupt model-counts.json is quarantined before rename and new job counts are preserved.
	finishTaskJob(t, store, "aged-good", "model-a", "ok", "")
	if err := store.MarkText("aged-good", Good, ""); err != nil {
		t.Fatal(err)
	}
	countsFile := filepath.Join(store.StateDir(), "model-counts.json")
	if err := os.WriteFile(countsFile, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	*now = base.Add(8 * 24 * time.Hour)
	cleared, err := store.PruneHistory(config.History{KeepDays: 7, LimitBytes: config.HistoryLimitOff})
	if err != nil || len(cleared) != 1 || cleared[0].Name != "aged-good" {
		t.Fatalf("PruneHistory with corrupt counts = %+v, err=%v", cleared, err)
	}
	matches, _ := filepath.Glob(filepath.Join(store.StateDir(), "model-counts.json.corrupt-*"))
	if len(matches) != 1 {
		t.Fatalf("expected 1 quarantined counts file, got %v", matches)
	}
	counts, err := store.ModelCounts(nil)
	if err != nil || len(counts) != 1 || counts[0].Model != "model-a" || counts[0].Good != 1 {
		t.Fatalf("ModelCounts after quarantine = %+v, err=%v", counts, err)
	}

	// 2) Unreadable/unwritable model-counts.json blocks rename so the job and counts are NOT lost.
	*now = base.Add(10 * 24 * time.Hour)
	finishTaskJob(t, store, "protected-job", "model-b", "ok", "")
	if err := os.Remove(countsFile); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(countsFile, 0o700); err != nil { // directory at counts path causes PrepareCounts read error
		t.Fatal(err)
	}
	*now = base.Add(20 * 24 * time.Hour)
	cleared, err = store.PruneHistory(config.History{KeepDays: 7, LimitBytes: config.HistoryLimitOff})
	if err == nil || len(cleared) != 0 {
		t.Fatalf("expected error and 0 cleared when counts path is unreadable, got %+v, %v", cleared, err)
	}
	if _, err := store.Get("protected-job"); err != nil {
		t.Fatalf("job was removed despite counts failure: %v", err)
	}
	if err := os.Remove(countsFile); err != nil {
		t.Fatal(err)
	}

	// 3) Crash recovery applies .removed-*/counts.json once (when job/ exists) and ignores pre-rename orphans.
	postRename := filepath.Join(store.folder, ".removed-post")
	if err := os.MkdirAll(filepath.Join(postRename, "job"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := files.WriteJSON(filepath.Join(postRename, orphanCountsFile), []history.ModelCount{
		{Model: "model-crash", Jobs: 1, Real: 2, Wrong: 1},
	}); err != nil {
		t.Fatal(err)
	}
	preRename := filepath.Join(store.folder, ".removed-pre")
	if err := os.MkdirAll(preRename, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := files.WriteJSON(filepath.Join(preRename, orphanCountsFile), []history.ModelCount{
		{Model: "model-never", Jobs: 1, Real: 9},
	}); err != nil {
		t.Fatal(err)
	}

	if err := store.Recover(); err != nil {
		t.Fatal(err)
	}
	if err := store.Recover(); err != nil { // second run must not double-count
		t.Fatal(err)
	}
	got, err := history.LoadCounts(store.StateDir())
	if err != nil || len(got) != 1 || got[0].Model != "model-crash" || got[0].Real != 2 || got[0].Wrong != 1 {
		t.Fatalf("recovered counts = %+v, err=%v", got, err)
	}
}

func TestHistoryMarkSeenWaitsForMarksLock(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	store, _ := newClockStore(t, base)

	finishTaskJob(t, store, "contended-job", "m1", "ok", "")
	lock, err := files.Lock(store.path("contended-job", "marks.lock"))
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(60 * time.Millisecond)
		_ = lock.Close()
	}()

	if err := store.MarkSeen("contended-job"); err != nil {
		t.Fatalf("MarkSeen did not wait for marks.lock: %v", err)
	}
	job, err := store.Get("contended-job")
	if err != nil || !job.Seen {
		t.Fatalf("expected Seen=true, got %+v, err=%v", job, err)
	}
}
