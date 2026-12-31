package queue

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/llm"
)

// ClearPreferWorker clears automatic retry preferences for a worker that became Gone or Problem.
// User-pinned workers (PinnedWorker from `sq retry --on WORKER`) are never cleared automatically.
func (s *Store) ClearPreferWorker(workerName string) error {
	if workerName == "" {
		return nil
	}
	entries, err := os.ReadDir(s.folder)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !config.ValidName(name) {
			continue
		}
		state, err := s.progress(name)
		if err != nil || state.Phase != Waiting || state.PreferWorker != workerName {
			continue
		}
		if err := s.ClearPreference(name, workerName); err != nil {
			return err
		}
	}
	return nil
}

// Wait blocks until the job has ended and its lock is released, so retry or remove can run at once.
func (s *Store) Wait(ctx context.Context, name string) (Job, error) {
	return s.WaitNotify(ctx, name, nil)
}

// WaitNotify blocks until the job ends, invoking onRetry whenever RetryStatus changes while waiting.
func (s *Store) WaitNotify(ctx context.Context, name string, onRetry func(string)) (Job, error) {
	lastStatus := ""
	for {
		job, err := s.Get(name)
		if err != nil {
			return job, err
		}
		if job.Phase == Waiting && job.RetryStatus != "" && job.RetryStatus != lastStatus {
			lastStatus = job.RetryStatus
			if onRetry != nil {
				onRetry(lastStatus)
			}
		}
		if job.Phase != Waiting {
			lock, lerr := s.lock(name)
			if errors.Is(lerr, files.ErrLocked) {
				select {
				case <-ctx.Done():
					return Job{}, ctx.Err()
				case <-time.After(25 * time.Millisecond):
				}
				continue
			}
			if lerr != nil {
				return Job{}, lerr
			}
			job, err = s.Get(name)
			_ = lock.Close()
			if err != nil || job.Phase != Waiting {
				return job, err
			}
		}
		select {
		case <-ctx.Done():
			return Job{}, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// Retry puts a job that ended back in the queue. The old sessions and results stay.
func (s *Store) Retry(name string) error {
	return s.RetryWith(name, RetryOptions{})
}

// RetryWith puts an ended job back in the queue with optional worker or model overrides.
func (s *Store) RetryWith(name string, opts RetryOptions) error {
	if opts.Worker != "" && !config.ValidName(opts.Worker) {
		return fmt.Errorf("%q is not a valid worker name", opts.Worker)
	}
	if opts.Model != "" && !llm.ValidModel(opts.Model) {
		return fmt.Errorf("%q is not a valid model name", opts.Model)
	}
	lock, err := s.lock(name)
	if err != nil {
		return err
	}
	defer lock.Close()
	state, err := s.progress(name)
	if err != nil {
		return err
	}
	if state.Phase == Waiting {
		return fmt.Errorf("%s is already in the queue", name)
	}
	sessions, err := s.sessions(name)
	if err != nil {
		return err
	}
	for _, one := range sessions {
		if one.Number > state.Old && (one.Ended || one.Problem != "") {
			state.Old = sessions[len(sessions)-1].Number
			break
		}
	}
	_ = os.Remove(s.path(name, "seen"))
	var exclude []string
	if opts.ExcludeWorker != "" {
		exclude = []string{opts.ExcludeWorker}
	}
	pinned := cmp.Or(opts.Worker, state.PinnedWorker)
	if opts.ExcludeWorker != "" {
		pinned = opts.Worker // the user asked for another machine
	}
	return s.setProgress(name, progress{
		Phase:          Waiting,
		Old:            state.Old,
		Tries:          state.Tries,
		PinnedWorker:   pinned,
		ForceModel:     cmp.Or(opts.Model, state.ForceModel),
		ExcludeWorkers: exclude,
	})
}
