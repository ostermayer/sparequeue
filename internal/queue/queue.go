// Package queue keeps the jobs on the disk. Each job is a folder. Whoever changes it holds its lock.
package queue

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/kind"
)

type Phase string

const (
	Waiting Phase = "waiting"
	Done    Phase = "done"
	Failed  Phase = "failed"
)

// Job is what the user sees of a job.
type Job struct {
	Name         string    `json:"name"`
	Kind         string    `json:"kind"`
	Revision     string    `json:"revision,omitempty"` // empty without code
	Wanted       string    `json:"wanted_model,omitempty"`
	PausedBy     string    `json:"paused_by,omitempty"`
	PinnedWorker string    `json:"pinned_worker,omitempty"`
	PreferWorker string    `json:"prefer_worker,omitempty"`
	MinContext   int       `json:"min_context,omitempty"`
	Added        time.Time `json:"added"`
	Ended        time.Time `json:"ended,omitempty"`
	NextRetryAt  time.Time `json:"next_retry_at,omitempty"`
	Seen         bool      `json:"seen,omitempty"`
	Phase        Phase     `json:"phase"`
	Reason       string    `json:"reason,omitempty"`
	RetryStatus  string    `json:"retry_status,omitempty"`
	Diagnosis    string    `json:"diagnosis,omitempty"`
	NextStep     string    `json:"next_step,omitempty"`
	Tries        []Try     `json:"tries,omitempty"`
	Sessions     []Session `json:"sessions"`
}

// record is job.json. It never changes. The kind is a copy, so a changed file of the user has no effect on it.
type record struct {
	Kind     kind.Kind `json:"kind"`
	Revision string    `json:"revision,omitempty"`
	Model    string    `json:"model,omitempty"` // only this one may claim the job
	Added    time.Time `json:"added"`
}

// progress is state.json.
type progress struct {
	PausedModel    string         `json:"paused_model,omitempty"`
	PausedBy       string         `json:"paused_by,omitempty"`
	PausedAt       time.Time      `json:"paused_at,omitempty"`
	Ended          time.Time      `json:"ended,omitempty"`
	EndedBytes     int64          `json:"ended_bytes,omitempty"`
	Phase          Phase          `json:"phase"`
	Reason         string         `json:"reason,omitempty"`
	Attempts       int            `json:"attempts"` // in a row that brought no new step
	TotalFailures  int            `json:"total_failures,omitempty"`
	ProgressSteps  int            `json:"progress_steps,omitempty"`
	Stops          map[string]int `json:"stops,omitempty"`
	FailedBy       map[string]int `json:"failed_by,omitempty"`
	Old            int            `json:"old"` // sessions up to this number are closed. A retry starts after them.
	Tries          []Try          `json:"tries,omitempty"`
	NextRetryAt    time.Time      `json:"next_retry_at,omitempty"`
	RetryStatus    string         `json:"retry_status,omitempty"`
	Diagnosis      string         `json:"diagnosis,omitempty"`
	NextStep       string         `json:"next_step,omitempty"`
	PinnedWorker   string         `json:"pinned_worker,omitempty"` // user choice via --on WORKER; never cleared automatically
	PreferWorker   string         `json:"prefer_worker,omitempty"` // automatic same-machine retry preference
	ExcludeWorkers []string       `json:"exclude_workers,omitempty"`
	MinContext     int            `json:"min_context,omitempty"`
	RetryHint      string         `json:"retry_hint,omitempty"`
	SameMachineTry int            `json:"same_machine_try,omitempty"`
	ForceModel     string         `json:"force_model,omitempty"`
}

// Store is the folder with all jobs.
type Store struct {
	folder        string
	cache         cache
	ExportLimits  ExportLimits
	Limits        config.Limits    // used by crash recovery; zero fields fall back to config.DefaultLimits
	Now           func() time.Time // nil uses time.Now
	OnRecoverWarn func(string)     // optional log callback for quarantined orphan recovery files
	pruning       sync.Mutex       // two cleanups at once would each remove a result for the same excess
	walkDirs      atomic.Int64     // test observability: directory walks in dirBytes
	walkFiles     atomic.Int64     // test observability: files visited in dirBytes
}

func (s *Store) effectiveLimits() config.Limits {
	l, d := s.Limits, config.DefaultLimits
	if l.Tokens <= 0 {
		l.Tokens = d.Tokens
	}
	if l.Repeats <= 0 {
		l.Repeats = d.Repeats
	}
	return l
}

func Open(state string) (*Store, error) {
	folder := filepath.Join(state, "jobs")
	if err := files.PrivateFolder(state); err != nil {
		return nil, err
	}
	return &Store{folder: folder}, files.PrivateFolder(folder)
}

// StateDir returns the parent STATE directory of this queue store.
func (s *Store) StateDir() string { return filepath.Dir(s.folder) }

func (s *Store) path(name string, parts ...string) string {
	return filepath.Join(append([]string{s.folder, name}, parts...)...)
}

func (s *Store) mustExist(name string) error {
	if !config.ValidName(name) {
		return fmt.Errorf("%q is not a valid name: use a-z, 0-9 and -", name)
	}
	if _, err := os.Stat(s.path(name)); errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("there is no job %q", name)
	} else if err != nil {
		return err
	}
	return nil
}

// List returns all jobs, the oldest first. A damaged one is shown as failed and hides no other.
func (s *Store) List() ([]Job, error) {
	entries, err := os.ReadDir(s.folder)
	if err != nil {
		return nil, err
	}
	jobs := []Job{}
	for _, entry := range entries {
		if !config.ValidName(entry.Name()) { // a job that is being added or removed
			continue
		}
		job, err := s.Get(entry.Name())
		if errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			job = Job{Name: entry.Name(), Phase: Failed, Reason: "damaged: " + err.Error(), Sessions: []Session{}}
		}
		jobs = append(jobs, job)
	}
	slices.SortStableFunc(jobs, func(a, b Job) int {
		return cmp.Or(a.Added.Compare(b.Added), cmp.Compare(a.Name, b.Name))
	})
	return jobs, nil
}

// Get returns one job with its sessions and findings.
func (s *Store) Get(name string) (Job, error) {
	if err := s.mustExist(name); err != nil {
		return Job{}, err
	}
	var fixed record
	if err := readJSON(s.path(name, "job.json"), &fixed); err != nil {
		return Job{}, err
	}
	state, err := s.progress(name)
	if err != nil {
		return Job{}, err
	}
	sessions, err := s.sessions(name)
	ended := state.Ended
	if ended.IsZero() && state.Phase != Waiting {
		ended = fallbackEnded(fixed.Added, sessions)
	}
	return Job{
		Name: name, Kind: fixed.Kind.Name, Revision: fixed.Revision, Wanted: cmp.Or(state.ForceModel, fixed.Model, state.PausedModel),
		PausedBy: state.PausedBy, PinnedWorker: state.PinnedWorker, PreferWorker: state.PreferWorker, MinContext: state.MinContext,
		Added: fixed.Added, Ended: ended, NextRetryAt: state.NextRetryAt, Seen: s.isSeen(name),
		Phase: state.Phase, Reason: state.Reason, RetryStatus: state.RetryStatus,
		Diagnosis: state.Diagnosis, NextStep: state.NextStep, Tries: state.Tries, Sessions: sessions,
	}, err
}

func (s *Store) progress(name string) (progress, error) {
	var state progress
	err := readJSON(s.path(name, "state.json"), &state)
	return state, err
}

func (s *Store) setProgress(name string, state progress) error {
	return files.WriteJSON(s.path(name, "state.json"), state)
}

func (s *Store) lock(name string) (*files.FileLock, error) {
	if err := s.mustExist(name); err != nil {
		return nil, err
	}
	lock, err := files.Lock(s.path(name, "lock"))
	if errors.Is(err, files.ErrLocked) {
		return nil, fmt.Errorf("%s is being worked on now: %w", name, err)
	}
	return lock, err
}

// Remove deletes a job with its code and results.
func (s *Store) Remove(name string) error {
	lock, err := s.lock(name)
	if err != nil {
		return err
	}
	defer lock.Close()
	trash, err := os.MkdirTemp(s.folder, ".removed-")
	if err != nil {
		return err
	}
	busy, _ := files.Lock(filepath.Join(trash, ".busy"))
	defer func() {
		if busy != nil {
			_ = busy.Close()
		}
	}()
	gone := filepath.Join(trash, "job")
	if err := os.Rename(s.path(name), gone); err != nil {
		_ = files.RemoveTree(trash)
		return err
	}
	return files.RemoveTree(trash)
}

func readJSON(path string, value any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, value); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}
