package queue

import (
	"cmp"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/history"
)

// UnseenSpaceGrace protects recently ended unopened jobs from space-limit pruning.
const UnseenSpaceGrace = 24 * time.Hour

// HistorySummary reports active retention settings, ended job count, unseen count, and disk usage.
type HistorySummary struct {
	Confirmed       []history.Reference `json:"-"`
	Settings        config.History      `json:"settings"`
	Count           int                 `json:"count"`
	Unseen          int                 `json:"unseen"`
	Bytes           int64               `json:"bytes"`
	OverLimitUnseen int                 `json:"over_limit_unseen,omitempty"`
}

// ClearedJob describes one ended job removed from history.
type ClearedJob struct {
	Name   string
	Bytes  int64
	Reason string // "age", "limit", or "clear"
}

type historyItem struct {
	name  string
	ended time.Time
	bytes int64
	seen  bool
}

// MarkSeen records that a human opened the job (UI Enter or `sq show NAME`).
func (s *Store) MarkSeen(name string) error {
	if err := s.mustExist(name); err != nil {
		return err
	}
	lock, err := s.lockMarks(name)
	if err != nil {
		return err
	}
	defer lock.Close()
	return files.Write(s.path(name, "seen"), []byte(s.now().UTC().Format(time.RFC3339)+"\n"))
}

func (s *Store) lockMarks(name string) (*files.FileLock, error) {
	path := s.path(name, "marks.lock")
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		lock, err := files.Lock(path)
		if err == nil || !errors.Is(err, files.ErrLocked) || time.Now().After(deadline) {
			return lock, err
		}
	}
}

func (s *Store) isSeen(name string) bool {
	info, err := os.Lstat(s.path(name, "seen"))
	return err == nil && info.Mode().IsRegular()
}

func fallbackEnded(added time.Time, sessions []Session) time.Time {
	best := added
	for _, one := range sessions {
		if one.Last.After(best) {
			best = one.Last
		}
	}
	return best
}

// ClearsTomorrow reports whether an unopened ended job will clear by age within 24 hours.
func ClearsTomorrow(job Job, settings config.History, now time.Time) bool {
	if job.Phase == Waiting || job.Seen || job.Ended.IsZero() {
		return false
	}
	keepDays := settings.EffectiveKeepDays()
	if keepDays <= 0 {
		return false
	}
	remaining := job.Ended.Add(time.Duration(keepDays) * 24 * time.Hour).Sub(now)
	return remaining > 0 && remaining <= 24*time.Hour
}

// HistorySummary inspects ended jobs without locking running work.
func (s *Store) HistorySummary(settings config.History) (HistorySummary, error) {
	items, err := s.endedItems()
	if err != nil {
		return HistorySummary{}, err
	}
	now := s.now()
	out := HistorySummary{Settings: settings, Count: len(items)}
	var protectedCount int
	var protectedBytes int64
	for _, item := range items {
		out.Confirmed = append(out.Confirmed, item.reference())
		out.Bytes += item.bytes
		if !item.seen {
			out.Unseen++
			if isProtectedUnseen(item, now) {
				protectedCount++
				protectedBytes += item.bytes
			}
		}
	}
	limitBytes := settings.EffectiveLimitBytes()
	if limitBytes > 0 && out.Bytes > limitBytes && protectedBytes > limitBytes {
		out.OverLimitUnseen = protectedCount
	}
	return out, nil
}

// CountWouldPrune reports how many ended jobs settings would remove right now.
func (s *Store) CountWouldPrune(settings config.History) (int, error) {
	if err := settings.Check(); err != nil {
		return 0, err
	}
	items, err := s.endedItems()
	if err != nil {
		return 0, err
	}
	now := s.now()
	keepDays := settings.EffectiveKeepDays()
	limitBytes := settings.EffectiveLimitBytes()

	pruned := 0
	var remaining []historyItem
	var totalBytes int64
	for _, item := range items {
		if pastAgeLimit(item, keepDays, now) {
			pruned++
			continue
		}
		remaining = append(remaining, item)
		totalBytes += item.bytes
	}
	if limitBytes > 0 && totalBytes > limitBytes {
		for _, item := range remaining {
			if totalBytes <= limitBytes {
				break
			}
			if isProtectedUnseen(item, now) {
				continue
			}
			pruned++
			totalBytes -= item.bytes
		}
	}
	return pruned, nil
}

// ModelCounts merges live job verdict counts with archived model counts from cleared jobs.
func (s *Store) ModelCounts(jobs []Job) ([]Count, error) {
	live := CountByModel(jobs)
	archived, err := history.LoadCounts(s.StateDir())
	if err != nil {
		return nil, err
	}
	if len(archived) == 0 {
		return live, nil
	}
	byModel := map[string]*Count{}
	for _, c := range live {
		cp := c
		byModel[c.Model] = &cp
	}
	for _, a := range archived {
		cur := byModel[a.Model]
		if cur == nil {
			cur = &Count{Model: a.Model}
			byModel[a.Model] = cur
		}
		cur.Jobs += a.Jobs
		cur.Real += a.Real
		cur.Wrong += a.Wrong
		cur.Good += a.Good
		cur.Bad += a.Bad
	}
	out := make([]Count, 0, len(byModel))
	for _, c := range byModel {
		out = append(out, *c)
	}
	slices.SortFunc(out, func(a, b Count) int { return cmp.Compare(a.Model, b.Model) })
	return out, nil
}

func (s *Store) endedItems() ([]historyItem, error) {
	entries, err := os.ReadDir(s.folder)
	if err != nil {
		return nil, err
	}
	var items []historyItem
	for _, entry := range entries {
		name := entry.Name()
		if !config.ValidName(name) {
			continue
		}
		state, err := s.progress(name)
		if err != nil || state.Phase == Waiting {
			continue
		}
		ended := state.Ended
		if ended.IsZero() {
			if job, jerr := s.Get(name); jerr == nil {
				ended = job.Ended
			}
		}
		bytes := state.EndedBytes
		if bytes <= 0 {
			bytes = s.dirBytes(s.path(name))
		}
		items = append(items, historyItem{
			name:  name,
			ended: ended,
			bytes: bytes,
			seen:  s.isSeen(name),
		})
	}
	slices.SortStableFunc(items, func(a, b historyItem) int {
		return cmp.Or(a.ended.Compare(b.ended), cmp.Compare(a.name, b.name))
	})
	return items, nil
}

// dirBytes sums sizes of regular files inside root without following symlinks and records walk counts.
func (s *Store) dirBytes(root string) int64 {
	s.walkDirs.Add(1)
	total, seenFiles := walkDirBytes(root)
	s.walkFiles.Add(seenFiles)
	return total
}

// safeDirBytes sums sizes of regular files inside root without ever following symlinks.
func safeDirBytes(root string) int64 {
	total, _ := walkDirBytes(root)
	return total
}

func walkDirBytes(root string) (total, seenFiles int64) {
	_ = filepath.WalkDir(root, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || entry.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		seenFiles++
		if info, err := entry.Info(); err == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total, seenFiles
}

// WalkCounts returns how many job directory walks and regular files dirBytes visited.
func (s *Store) WalkCounts() (dirs, files int64) {
	return s.walkDirs.Load(), s.walkFiles.Load()
}
