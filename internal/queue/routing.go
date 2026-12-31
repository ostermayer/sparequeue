package queue

import (
	"slices"
	"time"
)

const stopLimit = 3

// AbleWorkers returns connected workers that can run this model and context.
// When prefer is non-empty, an enrolled worker in its startup grace window may be included for its own preference only.
type AbleWorkers func(wanted string, minContext int, prefer string) []string

func (p *progress) clearPreference() {
	p.PreferWorker, p.RetryStatus, p.RetryHint = "", "", ""
	p.SameMachineTry = 0
}

func (p *progress) retarget(worker string) {
	p.PinnedWorker = worker
	p.clearPreference()
	p.ExcludeWorkers, p.Stops = nil, nil
	p.NextRetryAt = time.Time{}
	p.Diagnosis, p.NextStep = "", ""
	p.PausedModel, p.PausedBy, p.PausedAt = "", "", time.Time{}
	p.MinContext = 0
}

// Exclusions are relative. If every able worker has failed, one must still be able to run.
func (p progress) rank(worker string) int {
	switch {
	case p.Stops[worker] >= stopLimit:
		return 2
	case slices.Contains(p.ExcludeWorkers, worker):
		return 1
	default:
		return 0
	}
}

func (p progress) candidates(wanted string, opts ClaimOptions) []string {
	if opts.AbleWorkers == nil || p.PreferWorker == "" && p.rank(opts.Worker) == 0 {
		return nil
	}
	return opts.AbleWorkers(wanted, p.MinContext, p.PreferWorker)
}

func (p *progress) mayClaim(name, wanted string, opts ClaimOptions) bool {
	if wanted != "" && wanted != opts.Model || p.PausedModel != "" && p.PausedModel != opts.Model ||
		p.MinContext > 0 && opts.Context <= p.MinContext {
		return false
	}
	if p.PinnedWorker != "" {
		return p.PinnedWorker == opts.Worker
	}
	if p.PausedBy != "" && opts.Worker != p.PausedBy && !opts.ModelPinned {
		return false
	}
	if p.PausedModel != "" {
		wanted = p.PausedModel
	}
	able := p.candidates(wanted, opts)
	best := p.rank(opts.Worker)
	for _, w := range able {
		best = min(best, p.rank(w))
	}
	if p.PreferWorker != "" && opts.AbleWorkers != nil && (!slices.Contains(able, p.PreferWorker) || p.rank(p.PreferWorker) > best) {
		p.clearPreference()
	}
	if p.rank(opts.Worker) > best {
		return false
	}
	if p.PreferWorker != "" && opts.Worker != "" {
		return opts.Worker == p.PreferWorker
	}
	return best > 0 || p.PausedModel != "" || opts.YieldToHigher == nil ||
		!opts.YieldToHigher(name, wanted, p.MinContext, p.ExcludeWorkers)
}

func (s *Store) ClearPreference(name, worker string) error {
	lock, err := s.lock(name)
	if err != nil {
		return nil
	}
	defer lock.Close()
	state, err := s.progress(name)
	if err != nil || state.Phase != Waiting || state.PreferWorker != worker {
		return err
	}
	state.clearPreference()
	return s.setProgress(name, state)
}

// Stopped releases a deliberate stop without spending a retry or reserving the job.
func (c *Claim) Stopped(worker string) error {
	state, err := c.store.progress(c.Name)
	if err != nil {
		return err
	}
	if state.Stops == nil {
		state.Stops = map[string]int{}
	}
	state.Stops[worker] = min(state.Stops[worker]+1, stopLimit)
	if state.Stops[worker] >= stopLimit {
		state.ExcludeWorkers = addUnique(state.ExcludeWorkers, worker)
	}
	state.clearPreference()
	state.PausedModel, state.PausedBy, state.PausedAt = "", "", time.Time{}
	state.ProgressSteps = max(state.ProgressSteps, c.PriorSteps+c.Log.State().Steps)
	return c.store.setProgress(c.Name, state)
}
