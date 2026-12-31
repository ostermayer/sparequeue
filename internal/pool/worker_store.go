package pool

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/ostermayer/sparequeue/internal/files"
)

// Joined is persisted on the worker in STATE/pool/joined.json.
type Joined struct {
	Alternates     []string  `json:"alternates,omitempty"`
	HubAddress     string    `json:"hub_address"`
	HubFingerprint string    `json:"hub_fingerprint"`
	WorkerName     string    `json:"worker_name"`
	Joined         time.Time `json:"joined"`
}

func (s *Store) joinedPath() string    { return filepath.Join(s.dir, "joined.json") }
func (s *Store) workerKeyPath() string { return filepath.Join(s.dir, "worker-key.pem") }

// SaveJoined writes the worker's joined hub record atomically.
func (s *Store) SaveJoined(joined Joined) error {
	lock, err := s.lockWait()
	if err != nil {
		return err
	}
	defer lock.Close()
	return files.WriteJSON(s.joinedPath(), joined)
}

// saveWorkerIdentity persists worker-key.pem and joined.json together under pool.lock.
func (s *Store) saveWorkerIdentity(key *Key, joined Joined) error {
	lock, err := s.lockWait()
	if err != nil {
		return err
	}
	defer lock.Close()
	prevKey, prevErr := readPrivateKeyFile(s.workerKeyPath())
	if err := writeKey(s.workerKeyPath(), key.Private); err != nil {
		return err
	}
	if err := files.WriteJSON(s.joinedPath(), joined); err != nil {
		if prevErr == nil {
			_ = files.Write(s.workerKeyPath(), prevKey)
		} else if errors.Is(prevErr, os.ErrNotExist) {
			_ = os.Remove(s.workerKeyPath())
		}
		return err
	}
	return nil
}

// loadWorkerIdentity reads joined.json and worker-key.pem together under pool.lock.
func (s *Store) loadWorkerIdentity() (Joined, *Key, error) {
	lock, err := s.lockWait()
	if err != nil {
		return Joined{}, nil, err
	}
	defer lock.Close()
	joined, err := s.readJoined()
	if err != nil {
		return Joined{}, nil, err
	}
	key, err := LoadKey(s.workerKeyPath(), "sparequeue-worker", false)
	if err != nil {
		return Joined{}, nil, err
	}
	return joined, key, nil
}

// LoadJoined reads the worker's joined hub record.
func (s *Store) LoadJoined() (Joined, error) {
	lock, err := s.lockWait()
	if err != nil {
		return Joined{}, err
	}
	defer lock.Close()
	return s.readJoined()
}

func (s *Store) readJoined() (Joined, error) {
	var joined Joined
	data, err := os.ReadFile(s.joinedPath())
	if errors.Is(err, os.ErrNotExist) {
		return Joined{}, ErrNotJoined
	}
	if err != nil {
		return Joined{}, err
	}
	if err := json.Unmarshal(data, &joined); err != nil {
		return Joined{}, fmt.Errorf("%s: %w", s.joinedPath(), err)
	}
	return joined, nil
}

// RemoveJoined deletes the worker's joined and pending hub records and private keys.
func (s *Store) RemoveJoined() error {
	lock, err := s.lockWait()
	if err != nil {
		return err
	}
	defer lock.Close()
	var errs []error
	for _, p := range []string{s.joinedPath(), s.workerKeyPath(), s.pendingPath(), s.pendingKeyPath()} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// ForgetJoined deletes any local joined-hub state and worker private key under stateDir.
func ForgetJoined(stateDir string) error {
	dir := filepath.Join(stateDir, "pool")
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	store, err := Open(stateDir)
	if err != nil {
		return err
	}
	return store.RemoveJoined()
}

// AllowsModel reports whether this enrolled worker may advertise and claim model.
func (w EnrolledWorker) AllowsModel(model string) bool {
	return len(w.Models) == 0 || slices.Contains(w.Models, model)
}

// PinsModel reports whether this worker has an explicit hub-side pin allowing model.
func (w EnrolledWorker) PinsModel(model string) bool {
	return len(w.Models) > 0 && slices.Contains(w.Models, model)
}

// SetWorkerModels updates the pinned model list for an enrolled pool worker.
func (s *Store) SetWorkerModels(name string, models []string) error {
	return s.update(func(state *HubState) error {
		for i := range state.Workers {
			if state.Workers[i].Name == name {
				state.Workers[i].Models = slices.Clone(models)
				return nil
			}
		}
		return fmt.Errorf("worker %q is not enrolled", name)
	})
}

// A successful fallback cannot overwrite a concurrent leave or address refresh.
func (s *Store) saveRoute(before, after Joined) error {
	lock, err := s.lockWait()
	if err != nil {
		return err
	}
	defer lock.Close()
	current, err := s.readJoined()
	if err != nil {
		return err
	}
	if current.HubFingerprint != before.HubFingerprint || current.WorkerName != before.WorkerName || !current.Joined.Equal(before.Joined) || current.HubAddress != before.HubAddress || !slices.Equal(current.Alternates, before.Alternates) {
		return errors.New("the worker connection changed, retry sq join")
	}
	return files.WriteJSON(s.joinedPath(), after)
}
