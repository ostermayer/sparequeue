package queue

import (
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/history"
)

func retryAndFinish(t *testing.T, s *Store, name string) {
	t.Helper()
	if err := s.Retry(name); err != nil {
		t.Fatal(err)
	}
	end(t, take(t, s, "m"), "")
}

func TestPruneSkipsReplacedResults(t *testing.T) {
	for _, settings := range []config.History{{KeepDays: 1}, {KeepDays: config.HistoryForever, LimitBytes: 1}} {
		s, now := newClockStore(t, time.Now())
		finishTaskJob(t, s, "job", "m", "", "failed")
		*now = now.Add(48 * time.Hour)
		clock := s.Now
		// The first time check runs after selection and before taking the job lock.
		s.Now = func() time.Time {
			s.Now = clock
			retryAndFinish(t, s, "job")
			return *now
		}
		cleared, err := s.PruneHistory(settings)
		if err != nil || len(cleared) != 0 {
			t.Errorf("cleared a later result under %+v: %v, %v", settings, cleared, err)
		}
	}
}

func TestPruneRechecksAgeAndGrace(t *testing.T) {
	for _, settings := range []config.History{{KeepDays: 1}, {KeepDays: config.HistoryForever, LimitBytes: 1}} {
		s, now := newClockStore(t, time.Now())
		finishTaskJob(t, s, "job", "m", "ok", "")
		clock := s.Now
		s.Now = func() time.Time {
			s.Now = clock
			return now.Add(48 * time.Hour)
		}
		cleared, err := s.PruneHistory(settings)
		if err != nil || len(cleared) != 0 {
			t.Errorf("cleared a fresh result after a clock change: %v, %v", cleared, err)
		}
	}
}

func TestClearOnlyConfirmedResults(t *testing.T) {
	s, now := newClockStore(t, time.Now())
	finishTaskJob(t, s, "first", "m", "ok", "")
	finishTaskJob(t, s, "second", "m", "", "failed")
	preview, err := s.HistorySummary(config.History{})
	if err != nil || preview.Count != 2 {
		t.Fatalf("preview %+v: %v", preview, err)
	}
	*now = now.Add(time.Minute)
	retryAndFinish(t, s, "second")
	finishTaskJob(t, s, "third", "m", "ok", "")
	cleared, err := s.ClearHistoryConfirmed(preview.Confirmed, false)
	if err != nil || len(cleared) != 1 || cleared[0].Name != "first" {
		t.Fatalf("cleared %+v, %v", cleared, err)
	}
	for _, name := range []string{"second", "third"} {
		if _, err := s.Get(name); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRecoverCountsOnceAfterTotalsCommit(t *testing.T) {
	s, _ := newClockStore(t, time.Now())
	dir := filepath.Join(s.folder, ".removed-first")
	if err := os.MkdirAll(filepath.Join(dir, "job"), 0700); err != nil {
		t.Fatal(err)
	}
	delta := []history.ModelCount{{Model: "m", Jobs: 1, Good: 1}}
	path := filepath.Join(dir, orphanCountsFile)
	if err := files.WriteJSON(path, delta); err != nil {
		t.Fatal(err)
	}
	if err := s.applyOrphanCounts(dir); err != nil {
		t.Fatal(err)
	}
	// Model the crash just before deleting the recovery copy, then another clear.
	if err := files.WriteJSON(path, delta); err != nil {
		t.Fatal(err)
	}
	finishTaskJob(t, s, "second", "m", "ok", "")
	if _, err := s.ClearHistory(false); err != nil {
		t.Fatal(err)
	}
	checkRecoveredCounts(t, s)
}

func checkRecoveredCounts(t *testing.T, s *Store) {
	t.Helper()
	if err := s.Recover(); err != nil {
		t.Fatal(err)
	}
	counts, err := s.ModelCounts(nil)
	if err != nil || len(counts) != 1 || counts[0].Jobs != 2 || counts[0].Good != 1 {
		t.Fatalf("recovered counts %+v, %v", counts, err)
	}
}

func TestClearWaitsForMarksBeforeCounting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := newClockStore(t, time.Now())
		finishTaskJob(t, s, "job", "m", "ok", "")
		lock, err := s.lockMarks("job")
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		done := make(chan error, 1)
		go func() { _, err := s.ClearHistory(false); done <- err }()
		synctest.Wait()
		marks := map[string]mark{"1": {Verdict: Good, Time: time.Now()}}
		if err := files.WriteJSON(s.path("job", "marks.json"), marks); err != nil {
			t.Fatal(err)
		}
		if err := lock.Close(); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		counts, err := s.ModelCounts(nil)
		if err != nil || len(counts) != 1 || counts[0].Good != 1 {
			t.Fatalf("lost successful mark: %+v, %v", counts, err)
		}
	})
}

func TestClearAbortsUnreadableMarks(t *testing.T) {
	s, _ := newClockStore(t, time.Now())
	finishTaskJob(t, s, "job", "m", "ok", "")
	if err := files.Write(s.path("job", "marks.json"), []byte("{")); err != nil {
		t.Fatal(err)
	}
	cleared, err := s.ClearHistory(false)
	if err == nil || len(cleared) != 0 {
		t.Fatalf("cleared despite damaged marks: %+v, %v", cleared, err)
	}
	if _, err := os.Stat(s.path("job")); err != nil {
		t.Fatal(err)
	}
}

func TestPruneRechecksSavedRetention(t *testing.T) {
	s, now := newClockStore(t, time.Now())
	finishTaskJob(t, s, "job", "m", "ok", "")
	*now = now.Add(48 * time.Hour)
	clock := s.Now
	s.Now = func() time.Time {
		s.Now = clock
		if err := history.SaveSettings(s.StateDir(), config.History{KeepDays: config.HistoryForever, LimitBytes: config.HistoryLimitOff}); err != nil {
			t.Fatal(err)
		}
		return *now
	}
	cleared, err := s.PruneHistory(config.History{KeepDays: 1})
	if err != nil || len(cleared) != 0 {
		t.Fatalf("retention changed, cleared %+v, %v", cleared, err)
	}
}

func TestPruneRechecksSpaceLimit(t *testing.T) {
	s, now := newClockStore(t, time.Now())
	finishTaskJob(t, s, "first", "m", "ok", "")
	*now = now.Add(time.Hour)
	finishTaskJob(t, s, "second", "m", "ok", "")
	*now = now.Add(48 * time.Hour)
	sum, err := s.HistorySummary(config.History{})
	if err != nil {
		t.Fatal(err)
	}
	clock := s.Now
	s.Now = func() time.Time {
		s.Now = clock
		if err := s.Retry("second"); err != nil {
			t.Fatal(err)
		}
		return *now
	}
	cleared, err := s.PruneHistory(config.History{KeepDays: config.HistoryForever, LimitBytes: sum.Bytes - 1})
	if err != nil || len(cleared) != 0 {
		t.Fatalf("no longer over limit, cleared %+v, %v", cleared, err)
	}
}
