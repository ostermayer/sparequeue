package history

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/text"
)

const (
	workerHistoryFile = "worker-history.json"
	workerHistoryLock = "worker-history.lock"
	// WorkerHistorySafetyBytes leaves room for other fields in a 16 MiB status reply.
	// The oldest entries go first above 8 MiB, even with permanent retention.
	WorkerHistorySafetyBytes = 8 << 20

	OutcomeEnded       = "ended"
	OutcomeInterrupted = "interrupted"
)

// WorkerJob records minimal local facts about one job this worker ran.
// It never stores code, prompts, briefs, or model output.
type WorkerJob struct {
	Name       string    `json:"name"`
	Kind       string    `json:"kind,omitempty"`
	Model      string    `json:"model"`
	Started    time.Time `json:"started"`
	Ended      time.Time `json:"ended"`
	DurationMS int64     `json:"duration_ms"`
	Outcome    string    `json:"outcome"` // "ended" or "interrupted"
}

// WorkerSummary reports local worker history counts and disk usage.
type WorkerSummary struct {
	Confirmed []Reference    `json:"-"`
	Settings  config.History `json:"settings"`
	Count     int            `json:"count"`
	Bytes     int64          `json:"bytes"`
}

// WorkerStore manages STATE/worker-history.json on a worker computer.
type WorkerStore struct {
	stateDir string
	Now      func() time.Time
}

// OpenWorker opens the worker history store under stateDir.
func OpenWorker(stateDir string) (*WorkerStore, error) {
	if err := files.PrivateFolder(stateDir); err != nil {
		return nil, err
	}
	return &WorkerStore{stateDir: stateDir}, nil
}

func (s *WorkerStore) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *WorkerStore) path() string { return filepath.Join(s.stateDir, workerHistoryFile) }

// Record appends one sanitized job fact and applies the active rolling retention settings.
func (s *WorkerStore) Record(job WorkerJob) error {
	job = s.cleanJob(job)
	lock, err := lockState(s.stateDir, workerHistoryLock)
	if err != nil {
		return err
	}
	defer lock.Close()
	list, err := s.readUnlocked()
	if err != nil {
		return err
	}
	list = append(list, job)
	sortWorkerJobs(list)
	settings, err := LoadSettings(s.stateDir, config.History{})
	if err != nil {
		// Keep recording if safe, but never discard entries on a settings error.
		if len(fitWorkerJobs(list, WorkerHistorySafetyBytes)) != len(list) {
			return err
		}
		return files.WriteJSON(s.path(), list)
	}
	return files.WriteJSON(s.path(), trimWorkerJobs(list, settings, s.now()))
}

func (s *WorkerStore) cleanJob(job WorkerJob) WorkerJob {
	job.Name = text.Cut(text.Line(job.Name), 120)
	job.Kind = text.Cut(text.Line(job.Kind), 64)
	job.Model = text.Cut(text.Line(job.Model), 200)
	if job.Outcome != OutcomeEnded {
		job.Outcome = OutcomeInterrupted
	}
	if job.Ended.IsZero() {
		job.Ended = s.now().UTC()
	}
	if job.Started.IsZero() {
		job.Started = job.Ended
	}
	if job.DurationMS < 0 {
		job.DurationMS = 0
	}
	return job
}

// List returns worker job facts, newest ended first.
func (s *WorkerStore) List() ([]WorkerJob, error) {
	lock, err := lockState(s.stateDir, workerHistoryLock)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	list, err := s.readUnlocked()
	if err != nil {
		return nil, err
	}
	sortWorkerJobs(list)
	return list, nil
}

// Prune removes worker history entries past settings limits and returns how many were removed.
func (s *WorkerStore) Prune(settings config.History) (int, error) {
	if err := settings.Check(); err != nil {
		return 0, err
	}
	lock, err := lockState(s.stateDir, workerHistoryLock)
	if err != nil {
		return 0, err
	}
	defer lock.Close()
	list, err := s.readUnlocked()
	if err != nil {
		return 0, err
	}
	sortWorkerJobs(list)
	kept := trimWorkerJobs(list, settings, s.now())
	removed := len(list) - len(kept)
	if removed == 0 {
		return 0, nil
	}
	if err := files.WriteJSON(s.path(), kept); err != nil {
		return 0, err
	}
	return removed, nil
}

// CountWouldPrune reports how many worker history entries settings would remove now.
func (s *WorkerStore) CountWouldPrune(settings config.History) (int, error) {
	if err := settings.Check(); err != nil {
		return 0, err
	}
	list, err := s.List()
	if err != nil {
		return 0, err
	}
	kept := trimWorkerJobs(list, settings, s.now())
	return len(list) - len(kept), nil
}

// Clear removes all worker history entries and returns how many were cleared.
func (s *WorkerStore) Clear() (int, error) {
	lock, err := lockState(s.stateDir, workerHistoryLock)
	if err != nil {
		return 0, err
	}
	defer lock.Close()
	list, err := s.readUnlocked()
	if err != nil {
		return 0, err
	}
	err = os.Remove(s.path())
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return len(list), err
}

// Summary returns the entry count and on-disk byte size of worker history.
func (s *WorkerStore) Summary(settings config.History) (WorkerSummary, error) {
	lock, err := lockState(s.stateDir, workerHistoryLock)
	if err != nil {
		return WorkerSummary{}, err
	}
	defer lock.Close()
	list, err := s.readUnlocked()
	if err != nil {
		return WorkerSummary{}, err
	}
	sum := WorkerSummary{Settings: settings, Count: len(list)}
	for _, job := range list {
		sum.Confirmed = append(sum.Confirmed, Reference{Name: job.Name, Ended: job.Ended})
	}
	if info, err := os.Lstat(s.path()); err == nil && info.Mode().IsRegular() {
		sum.Bytes = info.Size()
	}
	return sum, nil
}

func (s *WorkerStore) readUnlocked() ([]WorkerJob, error) {
	data, err := os.ReadFile(s.path())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var list []WorkerJob
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("%s: %w", s.path(), err)
	}
	return list, nil
}

func sortWorkerJobs(list []WorkerJob) {
	slices.SortStableFunc(list, func(a, b WorkerJob) int {
		return cmp.Or(b.Ended.Compare(a.Ended), cmp.Compare(a.Name, b.Name))
	})
}

func trimWorkerJobs(list []WorkerJob, settings config.History, now time.Time) []WorkerJob {
	keepDays := settings.EffectiveKeepDays()
	var kept []WorkerJob
	for _, item := range list {
		if keepDays > 0 && !item.Ended.IsZero() && now.After(item.Ended) && now.Sub(item.Ended) >= time.Duration(keepDays)*24*time.Hour {
			continue
		}
		kept = append(kept, item)
	}
	limit := settings.EffectiveLimitBytes()
	if limit <= 0 || limit > WorkerHistorySafetyBytes {
		limit = WorkerHistorySafetyBytes
	}
	return fitWorkerJobs(kept, limit)
}

func fitWorkerJobs(jobs []WorkerJob, limit int64) []WorkerJob {
	// Match files.WriteJSON exactly without encoding the whole list for each eviction.
	size := int64(3) // brackets and final newline
	for i, job := range jobs {
		data, err := json.MarshalIndent(job, "  ", "  ")
		if err != nil {
			return jobs
		} // let the final write report the error
		size += int64(len(data) + 4) // indentation and separator
		if size > limit {
			return jobs[:i]
		}
	}
	return jobs
}
