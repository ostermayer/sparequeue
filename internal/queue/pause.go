package queue

import (
	"os"
	"syscall"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
)

// PauseGrace is how long a paused job reservation stays held while the pausing worker is gone.
const PauseGrace = 5 * time.Minute

// PausedJob describes an active same-model reservation recorded in state.json.
type PausedJob struct {
	Name   string
	Model  string
	Worker string
	At     time.Time
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// PausedJobs returns waiting jobs that currently hold a pause reservation.
func (s *Store) PausedJobs() ([]PausedJob, error) {
	entries, err := os.ReadDir(s.folder)
	if err != nil {
		return nil, err
	}
	var out []PausedJob
	for _, entry := range entries {
		name := entry.Name()
		if !config.ValidName(name) {
			continue
		}
		state, err := s.progress(name)
		if err != nil || state.Phase != Waiting || state.PausedModel == "" {
			continue
		}
		out = append(out, PausedJob{
			Name:   name,
			Model:  state.PausedModel,
			Worker: state.PausedBy,
			At:     state.PausedAt,
		})
	}
	return out, nil
}

// ClearPause removes a waiting job's pause reservation if the job is not currently claimed.
func (s *Store) ClearPause(expected PausedJob) error {
	name := expected.Name
	lock, err := s.lock(name)
	if err != nil {
		return nil
	}
	defer lock.Close()
	state, err := s.progress(name)
	if err != nil || state.Phase != Waiting || state.PausedModel == "" || state.PausedModel != expected.Model || state.PausedBy != expected.Worker || !state.PausedAt.Equal(expected.At) {
		return err
	}
	state.PausedModel, state.PausedBy, state.PausedAt = "", "", time.Time{}
	return s.setProgress(name, state)
}

// ReleasePausedBy clears every unclaimed pause reservation held by workerName.
func (s *Store) ReleasePausedBy(workerName string) error {
	if workerName == "" {
		return nil
	}
	paused, err := s.PausedJobs()
	if err != nil {
		return err
	}
	for _, one := range paused {
		if one.Worker != workerName {
			continue
		}
		if err := s.ClearPause(one); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) countPausedBy(workerName, exclude string) (int, error) {
	paused, err := s.PausedJobs()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, one := range paused {
		if one.Name != exclude && one.Worker == workerName {
			n++
		}
	}
	return n, nil
}

// RecordProgress resets the consecutive-failure streak in state.json after a clean stop with new steps.
// Resuming with new progress also ends any earlier pause reservation.
func (c *Claim) RecordProgress() error {
	return c.recordProgress("", "", c.Log.State().Steps > c.steps)
}

// ClearPause removes any pause reservation on this claimed job.
func (c *Claim) ClearPause() error {
	return c.recordProgress("", "", true)
}

// Pause reserves the job for workerName and model before another slot can take the lock.
// Only sessions with at least one completed step can reserve, capped at the worker's slot count.
func (c *Claim) Pause(workerName, model string, slots int) error {
	if c.Log.State().Steps < 1 {
		return c.RecordProgress()
	}
	// The job locks differ across slots. Serialize the count and save across all handles to this store.
	dir, err := os.Open(c.store.folder)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	count, err := c.store.countPausedBy(workerName, c.Name)
	if err != nil {
		return err
	}
	if count >= max(slots, 1) {
		return c.RecordProgress()
	}
	return c.recordProgress(workerName, model, false)
}

func (c *Claim) recordProgress(pausedBy, pausedModel string, clearPause bool) error {
	state, err := c.store.progress(c.Name)
	if err != nil {
		return err
	}
	changed := false
	total := c.PriorSteps + c.Log.State().Steps
	if total > state.ProgressSteps {
		state.Attempts = 0
		state.ProgressSteps = total
		changed = true
	}
	if clearPause && (state.PausedModel != "" || state.PausedBy != "" || !state.PausedAt.IsZero()) {
		state.PausedModel, state.PausedBy, state.PausedAt = "", "", time.Time{}
		changed = true
	}
	if pausedModel != "" && (state.PausedModel != pausedModel || state.PausedBy != pausedBy || state.PausedAt.IsZero()) {
		state.PausedModel, state.PausedBy, state.PausedAt = pausedModel, pausedBy, c.store.now().UTC()
		changed = true
	}
	if !changed {
		return nil
	}
	return c.store.setProgress(c.Name, state)
}
