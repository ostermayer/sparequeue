package history

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
)

func TestWorkerPermanentRetention(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenWorker(dir)
	if err != nil {
		t.Fatal(err)
	}
	settings := config.History{KeepDays: config.HistoryForever, LimitBytes: config.HistoryLimitOff}
	if err := SaveSettings(dir, settings); err != nil {
		t.Fatal(err)
	}
	entries := make([]WorkerJob, 2000)
	for i := range entries {
		entries[i] = WorkerJob{Name: "old", Ended: time.Now().Add(-60 * 24 * time.Hour)}
	}
	if err := files.WriteJSON(s.path(), entries); err != nil {
		t.Fatal(err)
	}
	if err := s.Record(WorkerJob{Name: "new"}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.List(); err != nil || len(got) != 2001 {
		t.Fatalf("kept %d entries, %v", len(got), err)
	}
}

func TestWorkerSettingsErrorKeepsHistory(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenWorker(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	s.Now = func() time.Time { return now }
	if err := s.Record(WorkerJob{Name: "old"}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(60 * 24 * time.Hour)
	if err := os.WriteFile(filepath.Join(dir, settingsFile), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.Record(WorkerJob{Name: "new"}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.List(); err != nil || len(got) != 2 || got[1].Name != "old" {
		t.Fatalf("kept %+v, %v", got, err)
	}
}

func TestWorkerClearOnlyConfirmedEntries(t *testing.T) {
	s, err := OpenWorker(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := s.Record(WorkerJob{Name: "job", Ended: now}); err != nil {
		t.Fatal(err)
	}
	preview, err := s.Summary(config.History{})
	if err != nil || preview.Count != 1 {
		t.Fatalf("preview %+v, %v", preview, err)
	}
	if err := s.Record(WorkerJob{Name: "job", Ended: now.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	n, err := s.ClearConfirmed(preview.Confirmed)
	if err != nil || n != 1 {
		t.Fatalf("cleared %d entries, %v", n, err)
	}
	if got, err := s.List(); err != nil || len(got) != 1 || !got[0].Ended.After(now) {
		t.Fatalf("kept %+v, %v", got, err)
	}
}

func TestWorkerHistorySafetyLimit(t *testing.T) {
	jobs := make([]WorkerJob, 9000)
	for i := range jobs {
		jobs[i] = WorkerJob{Name: "job", Model: strings.Repeat("&", 150), Ended: time.Now()}
	}
	settings := config.History{KeepDays: config.HistoryForever, LimitBytes: config.HistoryLimitOff}
	kept := trimWorkerJobs(jobs, settings, time.Now())
	if len(kept) == 0 || len(kept) >= len(jobs) {
		t.Fatalf("kept %d", len(kept))
	}
	for _, n := range []int{len(kept), len(kept) + 1} {
		data, err := json.MarshalIndent(jobs[:n], "", "  ")
		if err != nil || (len(data)+1 <= 8<<20) != (n == len(kept)) {
			t.Fatalf("kept %d; %d entries use %d bytes: %v", len(kept), n, len(data)+1, err)
		}
	}
}

func TestLegacyTotalsSurviveFirstTransaction(t *testing.T) {
	dir := t.TempDir()
	delta := []ModelCount{{Model: "m", Jobs: 1, Good: 1}}
	if err := files.WriteJSON(filepath.Join(dir, countsFile), delta); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareCounts(dir); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := AddCountsOnce(dir, ".removed-123", delta); err != nil {
			t.Fatal(err)
		}
	}
	if counts, err := LoadCounts(dir); err != nil || len(counts) != 1 || counts[0].Jobs != 2 || counts[0].Good != 2 {
		t.Fatalf("legacy counts: %+v, %v", counts, err)
	}
}
