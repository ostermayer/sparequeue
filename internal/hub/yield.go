package hub

import (
	"maps"
	"slices"
	"time"

	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
)

const (
	DefaultOrderHold = 10 * time.Second
	maxOrderTimers   = 1024
)

func (b *board) shouldYield(
	jobName, workerName, wantedModel string,
	minContext int,
	excludeWorkers []string,
	allow func(worker, model string) bool,
	slotsOf func(string) int,
	hold time.Duration,
) bool {
	if hold <= 0 {
		hold = DefaultOrderHold
	}
	for _, m := range b.eligibleWorkers(wantedModel, "", minContext, allow) {
		if m.Name == workerName {
			break
		}
		if !slices.Contains(excludeWorkers, m.Name) && m.hasFreeSlot(slotsOf) {
			return b.waitForHigher(jobName, hold)
		}
	}
	return false
}

func (m Machine) hasFreeSlot(slotsOf func(string) int) bool {
	slots := 1
	if slotsOf != nil {
		slots = max(slotsOf(m.Name), 1)
	}
	return len(m.Jobs) < slots && (m.State != llm.Working || slots > 1)
}

func (b *board) waitForHigher(jobName string, hold time.Duration) bool {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	now := b.now()
	if first, seen := b.claimableAt[jobName]; seen {
		return now.Sub(first) < hold
	}
	// No room for a new timer. Do not restart the wait for any other job.
	if len(b.claimableAt) >= maxOrderTimers {
		return false
	}
	if b.claimableAt == nil {
		b.claimableAt = map[string]time.Time{}
	}
	b.claimableAt[jobName] = now
	return true
}

// A job removed without a claim leaves its timer behind. Keep timers started
// during this scan, since the queue snapshot may predate their submission.
func (b *board) dropObsoleteTimers(jobs []queue.Job, start time.Time) {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	if len(b.claimableAt) == 0 {
		return
	}
	waiting := map[string]bool{}
	for _, job := range jobs {
		if _, tracked := b.claimableAt[job.Name]; tracked && job.Phase == queue.Waiting {
			waiting[job.Name] = true
		}
	}
	maps.DeleteFunc(b.claimableAt, func(name string, since time.Time) bool {
		return !waiting[name] && since.Before(start)
	})
}

func (b *board) clearClaimable(jobName string) {
	b.mutex.Lock()
	delete(b.claimableAt, jobName)
	b.mutex.Unlock()
}
