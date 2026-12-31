package queue

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/history"
)

const orphanCountsFile = "counts.json"

func (s *Store) archiveJob(job Job, size int64) (bool, int64, error) {
	if size <= 0 {
		size = s.dirBytes(s.path(job.Name))
	}
	delta := archivedCounts(job)
	if len(delta) > 0 {
		if _, err := history.PrepareCounts(s.StateDir()); err != nil {
			return false, 0, err
		}
	}
	trash, err := os.MkdirTemp(s.folder, ".removed-")
	if err != nil {
		return false, 0, err
	}
	busy, err := files.Lock(filepath.Join(trash, ".busy"))
	if err != nil {
		return false, 0, err
	}
	defer busy.Close()
	if err := s.stageRemoval(trash, job.Name, delta); err != nil {
		_ = files.RemoveTree(trash)
		return false, 0, err
	}
	if err := history.AddCountsOnce(s.StateDir(), filepath.Base(trash), delta); err != nil {
		return true, size, err
	}
	return true, size, files.RemoveTree(trash)
}

func (s *Store) stageRemoval(dir, name string, delta []history.ModelCount) error {
	if len(delta) > 0 {
		if err := files.WriteJSON(filepath.Join(dir, orphanCountsFile), delta); err != nil {
			return err
		}
	}
	if err := os.Rename(s.path(name), filepath.Join(dir, "job")); err != nil {
		return err
	}
	s.cache.dropPrefix(s.path(name) + string(filepath.Separator))
	return nil
}

func (s *Store) applyOrphanCounts(dir string) error {
	path := filepath.Join(dir, orphanCountsFile)
	// A crash before the rename left the original job in the queue.
	for _, file := range []string{path, filepath.Join(dir, "job")} {
		if _, err := os.Lstat(file); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
	}
	var delta []history.ModelCount
	if err := readJSON(path, &delta); err != nil {
		s.quarantineOrphan(path)
		return nil
	}
	if len(delta) > 0 {
		if _, err := history.PrepareCounts(s.StateDir()); err != nil {
			return err
		}
		if err := history.AddCountsOnce(s.StateDir(), filepath.Base(dir), delta); err != nil {
			return err
		}
	}
	_ = os.Remove(path)
	return nil
}

func (s *Store) quarantineOrphan(path string) {
	corrupt := filepath.Join(s.StateDir(), fmt.Sprintf("orphan-counts.corrupt-%d.json", s.now().UTC().UnixNano()))
	message := fmt.Sprintf("Moved damaged orphan counts to %s.", filepath.Base(corrupt))
	if err := os.Rename(path, corrupt); err != nil {
		_ = os.Remove(path)
		message = "Removed unreadable orphan counts from interrupted cleanup."
	}
	if s.OnRecoverWarn != nil {
		s.OnRecoverWarn(message)
	}
}

func archivedCounts(job Job) []history.ModelCount {
	var delta []history.ModelCount
	for _, c := range CountByModel([]Job{job}) {
		delta = append(delta, history.ModelCount{Model: c.Model, Jobs: c.Jobs, Real: c.Real, Wrong: c.Wrong, Good: c.Good, Bad: c.Bad})
	}
	return delta
}
