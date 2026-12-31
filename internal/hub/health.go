package hub

import (
	"fmt"
	"time"

	"github.com/ostermayer/sparequeue/internal/llm"
)

const quarantineRecoverWait = 10 * time.Minute

type machineHealth struct {
	failStreak    int
	failedJobs    map[string]bool
	quarantined   bool
	quarantinedAt time.Time
	problemReason string
	problemCode   llm.Reason
	sawGone       bool      // only Gone counts as offline while quarantined
	backSince     time.Time // continuous Available/Ready/Asleep start after Gone
}

func (h *machineHealth) onStatus(now time.Time, state llm.MachineState) {
	if !h.quarantined {
		return
	}
	switch state {
	case llm.Gone:
		// Only Gone counts as offline.
		h.sawGone = true
		h.backSince = time.Time{}
	case llm.Available, llm.Ready, llm.Asleep:
		if h.sawGone {
			if h.backSince.IsZero() {
				h.backSince = now
			} else if now.Sub(h.backSince) >= quarantineRecoverWait {
				h.quarantined = false
				h.quarantinedAt = time.Time{}
				h.failStreak = 0
				h.failedJobs = nil
				h.problemReason = ""
				h.problemCode = ""
				h.sawGone = false
				h.backSince = time.Time{}
			}
		}
	default:
		// Loading, Starting, Paused, Problem, Inactive break the 10-minute stability timer.
		h.backSince = time.Time{}
	}
}

func (h machineHealth) quarantineDetail(name string, now time.Time) string {
	detail := h.problemReason
	if h.sawGone && !h.backSince.IsZero() {
		rem := max(quarantineRecoverWait-now.Sub(h.backSince), time.Second)
		mins := max(int((rem+time.Minute-1)/time.Minute), 1)
		detail = fmt.Sprintf("%s; reconnected, stays out for %dm (or sq workers resume %s)", detail, mins, name)
	}
	return detail
}

func isMachineBlamable(code llm.Reason) bool {
	switch code {
	case llm.ReasonWorkerLost, llm.ReasonModelCrashed, llm.ReasonSandboxFailed,
		llm.ReasonMachineProblem, llm.ReasonNoProgress, llm.ReasonOther:
		return true
	default:
		return false
	}
}

func (b *board) recordSuccess(name string) {
	b.change(name, func(e *boardEntry) {
		e.health.failStreak = 0
		e.health.failedJobs = nil
	})
}

// recordFailure tracks consecutive machine failures and quarantines a bad machine
// after 3 failures in a row across at least 2 distinct jobs with no completion between them.
func (b *board) recordFailure(name, jobName string, code llm.Reason) (quarantinedNow bool, reason string) {
	if !isMachineBlamable(code) {
		return false, ""
	}
	now := b.now().UTC()
	b.change(name, func(e *boardEntry) {
		if e.health.quarantined {
			return
		}
		e.health.failStreak++
		if e.health.failedJobs == nil {
			e.health.failedJobs = map[string]bool{}
		}
		if jobName != "" {
			e.health.failedJobs[jobName] = true
		}
		if e.health.failStreak >= 3 && len(e.health.failedJobs) >= 2 {
			e.health.quarantined = true
			e.health.quarantinedAt = now
			e.health.problemCode = code
			e.health.problemReason = fmt.Sprintf("3 failures in a row (%s)", code.Label())
			e.health.sawGone = false
			e.health.backSince = time.Time{}
			quarantinedNow = true
			reason = e.health.problemReason
		}
	})
	return quarantinedNow, reason
}

func (b *board) applyQuarantine(name string, code llm.Reason, detail string, at time.Time) {
	b.change(name, func(e *boardEntry) {
		e.health.quarantined = true
		e.health.quarantinedAt = at
		e.health.problemCode = code
		e.health.problemReason = detail
		e.health.sawGone = false
		e.health.backSince = time.Time{}
	})
}

func (b *board) resumeWorker(name string) bool {
	found := false
	b.change(name, func(e *boardEntry) {
		found = true
		e.health.quarantined = false
		e.health.quarantinedAt = time.Time{}
		e.health.failStreak = 0
		e.health.failedJobs = nil
		e.health.problemReason = ""
		e.health.problemCode = ""
		e.health.sawGone = false
		e.health.backSince = time.Time{}
	})
	return found
}

func (b *board) isQuarantined(name string) bool {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	for _, e := range b.entries {
		if e.name == name {
			return e.health.quarantined
		}
	}
	return false
}

func (b *board) otherJobsFailedOnMachine(workerName, excludeJob string) bool {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	for _, e := range b.entries {
		if e.name == workerName {
			for j := range e.health.failedJobs {
				if j != excludeJob {
					return true
				}
			}
		}
	}
	return false
}

func (b *board) quarantinedMap() map[string]QuarantinedMachine {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	out := map[string]QuarantinedMachine{}
	for _, e := range b.entries {
		if e.health.quarantined {
			out[e.name] = QuarantinedMachine{
				Reason: e.health.problemCode,
				Detail: e.health.problemReason,
				At:     e.health.quarantinedAt,
			}
		}
	}
	return out
}

func (b *board) filterWorkers(wantedModel, pinnedWorker string, minContext int, allow func(worker, model string) bool, stateOK func(llm.MachineState) bool) []Machine {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	now := b.now()
	var out []Machine
	for _, e := range b.entries {
		if e.health.quarantined {
			continue
		}
		if pinnedWorker != "" && e.name != pinnedWorker {
			continue
		}
		m := e.machine(now)
		if !stateOK(m.State) || m.Model == "" {
			continue
		}
		if wantedModel != "" && m.Model != wantedModel {
			continue
		}
		if minContext > 0 && (m.Context <= 0 || m.Context <= minContext) {
			continue
		}
		if allow != nil && !allow(m.Name, m.Model) {
			continue
		}
		out = append(out, m)
	}
	return out
}

// ableWorkers counts connected non-quarantined machines that can run a job (including loading or working).
func (b *board) ableWorkers(wantedModel, pinnedWorker string, minContext int, allow func(worker, model string) bool) []Machine {
	return b.filterWorkers(wantedModel, pinnedWorker, minContext, allow, func(st llm.MachineState) bool {
		switch st {
		case llm.Ready, llm.Available, llm.Working, llm.Asleep, llm.Loading, llm.Starting:
			return true
		default:
			return false
		}
	})
}

// eligibleWorkers returns online, non-quarantined, schedulable machines that can claim a job now.
func (b *board) eligibleWorkers(wantedModel, pinnedWorker string, minContext int, allow func(worker, model string) bool) []Machine {
	return b.filterWorkers(wantedModel, pinnedWorker, minContext, allow, schedulable)
}
