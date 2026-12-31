package queue

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
)

// Two jobs that end together both start a cleanup. Together they must remove only one result.
func TestParallelPruneKeepsWhatFits(t *testing.T) {
	for range 20 {
		s, now := newClockStore(t, time.Now())
		for i := range 4 {
			finishTaskJob(t, s, fmt.Sprintf("job-%d", i), "m", "ok", "")
			*now = now.Add(time.Minute)
		}
		*now = now.Add(48 * time.Hour)
		sum, err := s.HistorySummary(config.History{})
		if err != nil {
			t.Fatal(err)
		}
		settings := config.History{KeepDays: config.HistoryForever, LimitBytes: sum.Bytes - 1}
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				if _, err := s.PruneHistory(settings); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if left, err := s.HistorySummary(config.History{}); err != nil || left.Count != 3 {
			t.Fatalf("%d results left, want 3 (%v)", left.Count, err)
		}
	}
}
