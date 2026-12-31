package queue

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/ostermayer/sparequeue/internal/files"
)

// Recover finishes the last disk writes after a hub restart, even if the
// requested worker has not come back, and cleans orphaned staging/removal folders.
func (s *Store) Recover() error {
	var problems []error
	if err := s.cleanOrphans(); err != nil {
		problems = append(problems, err)
	}
	jobs, err := s.List()
	if err != nil {
		return errors.Join(append(problems, err)...)
	}
	for _, job := range jobs {
		if job.Phase != Waiting || len(job.Sessions) == 0 {
			continue
		}
		if err := s.recoverJob(job.Name); err != nil {
			problems = append(problems, err)
		}
	}
	return errors.Join(problems...)
}

func (s *Store) cleanOrphans() error {
	entries, err := os.ReadDir(s.folder)
	if err != nil {
		return err
	}
	var problems []error
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, ".new-") && !strings.HasPrefix(name, ".removed-") {
			continue
		}
		dir := filepath.Join(s.folder, name)
		lock, err := files.Lock(filepath.Join(dir, ".busy"))
		if errors.Is(err, files.ErrLocked) {
			continue // actively being added or removed
		}
		if strings.HasPrefix(name, ".removed-") {
			if cerr := s.applyOrphanCounts(dir); cerr != nil {
				problems = append(problems, cerr)
				if err == nil {
					_ = lock.Close()
				}
				continue
			}
		}
		if err == nil {
			_ = lock.Close()
		}
		_ = files.RemoveTree(dir)
	}
	return errors.Join(problems...)
}

func (s *Store) recoverJob(name string) error {
	lock, err := s.lock(name)
	if err != nil { // removed or in use
		return nil
	}
	defer lock.Close()
	state, err := s.progress(name)
	if err != nil || state.Phase != Waiting {
		return err
	}
	sessions, err := s.sessions(name)
	if err != nil {
		return err
	}
	for _, one := range sessions {
		if one.Number > state.Old && one.completesRun() {
			priorTokens := 0
			for _, other := range sessions {
				if other.Number > state.Old && other.Number != one.Number {
					priorTokens += min(other.Tokens, math.MaxInt-priorTokens)
				}
			}
			return s.recoverEnd(name, one.Number, state.Old, priorTokens)
		}
	}
	return nil
}
