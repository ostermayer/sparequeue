package queue

import (
	"errors"
	"io/fs"
	"os"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/history"
)

func pastAgeLimit(item historyItem, keepDays int, now time.Time) bool {
	if keepDays <= 0 || item.ended.IsZero() || !now.After(item.ended) {
		return false
	}
	return now.Sub(item.ended) >= time.Duration(keepDays)*24*time.Hour
}

func isProtectedUnseen(item historyItem, now time.Time) bool {
	return !item.seen && !item.ended.IsZero() && now.Sub(item.ended) < UnseenSpaceGrace
}

func (item historyItem) reference() history.Reference {
	return history.Reference{Name: item.name, Ended: item.ended}
}

// PruneHistory applies age before space so that an expired result never displaces a newer one.
func (s *Store) PruneHistory(settings config.History) ([]ClearedJob, error) {
	if err := settings.Check(); err != nil {
		return nil, err
	}
	s.pruning.Lock()
	defer s.pruning.Unlock()
	items, err := s.endedItems()
	if err != nil {
		return nil, err
	}
	now := s.now()
	var cleared []ClearedJob
	var total int64
	var remaining []historyItem
	for _, item := range items {
		if pastAgeLimit(item, settings.EffectiveKeepDays(), now) {
			ok, err := s.clearSelected(item.reference(), "age", settings, &cleared)
			if err != nil {
				return cleared, err
			}
			if ok {
				continue
			}
		}
		total += item.bytes
		remaining = append(remaining, item)
	}
	return s.pruneSpace(remaining, settings, now, total, cleared)
}

func (s *Store) pruneSpace(items []historyItem, settings config.History, now time.Time, total int64, cleared []ClearedJob) ([]ClearedJob, error) {
	limit := settings.EffectiveLimitBytes()
	for _, item := range items {
		if limit <= 0 || total <= limit {
			break
		}
		if isProtectedUnseen(item, now) {
			continue
		}
		ok, err := s.clearSelected(item.reference(), "limit", settings, &cleared)
		if err != nil {
			return cleared, err
		}
		if ok {
			total -= item.bytes
		}
	}
	return cleared, nil
}

// ClearHistory takes a fresh snapshot for non-interactive clearing.
func (s *Store) ClearHistory(includeModelCounts bool) ([]ClearedJob, error) {
	items, err := s.endedItems()
	if err != nil {
		return nil, err
	}
	refs := make([]history.Reference, 0, len(items))
	for _, item := range items {
		refs = append(refs, item.reference())
	}
	return s.ClearHistoryConfirmed(refs, includeModelCounts)
}

// ClearHistoryConfirmed clears only results from the preview the user approved.
func (s *Store) ClearHistoryConfirmed(confirmed []history.Reference, includeModelCounts bool) ([]ClearedJob, error) {
	var cleared []ClearedJob
	for _, ref := range confirmed {
		if _, err := s.clearSelected(ref, "clear", config.History{}, &cleared); err != nil {
			return cleared, err
		}
	}
	if includeModelCounts {
		return cleared, history.ResetCounts(s.StateDir())
	}
	return cleared, nil
}

func (s *Store) clearEnded(name string) (bool, int64, error) {
	job, err := s.Get(name)
	if err != nil || job.Phase == Waiting {
		return false, 0, err
	}
	return s.clearResult(history.Reference{Name: name, Ended: job.Ended}, "clear", config.History{})
}

func (s *Store) clearSelected(ref history.Reference, reason string, settings config.History, cleared *[]ClearedJob) (bool, error) {
	ok, size, err := s.clearResult(ref, reason, settings)
	if ok {
		*cleared = append(*cleared, ClearedJob{Name: ref.Name, Bytes: size, Reason: reason})
	}
	return ok, err
}

func (s *Store) clearResult(ref history.Reference, reason string, settings config.History) (bool, int64, error) {
	lock, err := s.lock(ref.Name)
	if err != nil {
		if s.skipMissingOrBusy(ref.Name, err) {
			return false, 0, nil
		}
		return false, 0, err
	}
	defer lock.Close()
	// A mark that succeeds before the rename must be included in the archived counts.
	marks, err := s.lockMarks(ref.Name)
	if err != nil {
		return false, 0, err
	}
	defer marks.Close()
	job, err := s.Get(ref.Name)
	if err != nil || job.Phase != Failed && job.Phase != Done || ref.Ended.IsZero() || !job.Ended.Equal(ref.Ended) {
		return false, 0, err
	}
	if ok, err := s.stillRemovable(job, reason, settings); err != nil || !ok {
		return false, 0, err
	}
	state, err := s.progress(ref.Name)
	if err != nil {
		return false, 0, err
	}
	return s.archiveJob(job, state.EndedBytes)
}

func (s *Store) stillRemovable(job Job, reason string, settings config.History) (bool, error) {
	if reason == "clear" {
		return true, nil
	}
	active, err := history.LoadSettings(s.StateDir(), settings)
	if err != nil || active != settings {
		return false, err
	}
	item := historyItem{ended: job.Ended, seen: job.Seen}
	if reason == "age" {
		return pastAgeLimit(item, active.EffectiveKeepDays(), s.now()), nil
	}
	limit := active.EffectiveLimitBytes()
	if limit <= 0 || isProtectedUnseen(item, s.now()) {
		return false, nil
	}
	// A concurrent retry or clear may have brought the store back under its limit.
	items, err := s.endedItems()
	var total int64
	for _, current := range items {
		total += current.bytes
	}
	return total > limit, err
}

func (s *Store) skipMissingOrBusy(name string, err error) bool {
	if errors.Is(err, files.ErrLocked) || errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if !config.ValidName(name) {
		return false
	}
	_, err = os.Lstat(s.path(name))
	return errors.Is(err, fs.ErrNotExist)
}
