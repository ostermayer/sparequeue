package history

import (
	"slices"
	"time"

	"github.com/ostermayer/sparequeue/internal/files"
)

// Reference identifies a result across a confirmation prompt, even if the job runs again.
type Reference struct {
	Name  string
	Ended time.Time
}

// ClearConfirmed leaves any work that ended after the preview in worker history.
func (s *WorkerStore) ClearConfirmed(confirmed []Reference) (int, error) {
	lock, err := lockState(s.stateDir, workerHistoryLock)
	if err != nil {
		return 0, err
	}
	defer lock.Close()
	list, err := s.readUnlocked()
	if err != nil {
		return 0, err
	}
	kept := removeConfirmed(list, confirmed)
	if len(kept) == len(list) {
		return 0, nil
	}
	if err := files.WriteJSON(s.path(), kept); err != nil {
		return 0, err
	}
	return len(list) - len(kept), nil
}

func removeConfirmed(list []WorkerJob, confirmed []Reference) []WorkerJob {
	remaining := make(map[Reference]int, len(confirmed))
	for _, ref := range confirmed {
		remaining[Reference{ref.Name, ref.Ended.UTC()}]++
	}
	return slices.DeleteFunc(list, func(job WorkerJob) bool {
		ref := Reference{job.Name, job.Ended.UTC()}
		if remaining[ref] == 0 {
			return false
		}
		remaining[ref]--
		return true
	})
}
