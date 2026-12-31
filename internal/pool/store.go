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

const (
	maxActiveInvites = 32
)

// ErrInviteRefused is returned for any invalid, expired, used, or conflicting invite without leaking why.
var ErrInviteRefused = errors.New("invite refused")

// ErrNotJoined means this worker has not joined a pool hub.
var ErrNotJoined = errors.New("this worker has not joined a pool")

// StoredInvite holds only a hash of the invite secret on the hub.
type StoredInvite struct {
	ID         string    `json:"id"`
	Name       string    `json:"name,omitempty"`
	SecretHash string    `json:"secret_hash"`
	Expires    time.Time `json:"expires"`
	Failures   int       `json:"failures,omitempty"`
	Used       bool      `json:"used,omitempty"`
	UsedBy     string    `json:"used_by,omitempty"`
	UsedFrom   string    `json:"used_from,omitempty"`
	UsedAlert  bool      `json:"used_alert,omitempty"`
}

// EnrolledWorker is a worker pinned by its Ed25519 public key on the hub.
type EnrolledWorker struct {
	NeedsAddress bool      `json:"needs_address,omitempty"`
	InviteID     string    `json:"invite_id,omitempty"`
	Name         string    `json:"name"`
	PublicKey    string    `json:"public_key"`
	Fingerprint  string    `json:"fingerprint"`
	Slots        int       `json:"slots"`
	Models       []string  `json:"models,omitempty"` // optional hub-side pin of models this worker may offer
	Joined       time.Time `json:"joined"`
}

// HubState is persisted in STATE/pool/hub.json.
type HubState struct {
	Alternates []string         `json:"alternates,omitempty"`
	Listen     string           `json:"listen,omitempty"`
	Public     bool             `json:"public,omitempty"`
	Invites    []StoredInvite   `json:"invites,omitempty"`
	Pending    []PendingWorker  `json:"pending,omitempty"`
	Refused    []PendingMark    `json:"refused,omitempty"`
	Workers    []EnrolledWorker `json:"workers,omitempty"`
}

// Store owns STATE/pool files under exclusive locks.
type Store struct {
	dir string
}

// Open opens STATE/pool as a private folder.
func Open(stateDir string) (*Store, error) {
	dir := filepath.Join(stateDir, "pool")
	if err := errors.Join(files.PrivateFolder(stateDir), files.PrivateFolder(dir)); err != nil {
		return nil, err
	}
	return &Store{dir: dir}, nil
}

func (s *Store) lockWait() (*files.FileLock, error) {
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		lock, err := files.Lock(filepath.Join(s.dir, "pool.lock"))
		if err == nil || !errors.Is(err, files.ErrLocked) || time.Now().After(deadline) {
			return lock, err
		}
	}
}

func (s *Store) hubPath() string    { return filepath.Join(s.dir, "hub.json") }
func (s *Store) hubKeyPath() string { return filepath.Join(s.dir, "hub-key.pem") }

// HubKey loads or creates the hub's persistent Ed25519 identity.
func (s *Store) HubKey() (*Key, error) {
	lock, err := s.lockWait()
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	return LoadOrCreateKey(s.hubKeyPath(), "sparequeue-hub", true)
}

func (s *Store) HubState() (HubState, error) { return s.readHubState() }

func (s *Store) readHubState() (HubState, error) {
	var state HubState
	data, err := os.ReadFile(s.hubPath())
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return HubState{}, fmt.Errorf("%s: %w", s.hubPath(), err)
	}
	return state, nil
}

func (s *Store) writeHubState(state HubState) error { return files.WriteJSON(s.hubPath(), state) }

// SetListen configures or disables (when address == "") the hub's TLS listener address.
func (s *Store) SetListen(address string, public bool) error {
	if address == "" {
		return s.SetAddresses(nil, false)
	}
	return s.SetAddresses([]string{address}, public)
}

func (s *Store) update(fn func(*HubState) error) error {
	lock, err := s.lockWait()
	if err != nil {
		return err
	}
	defer lock.Close()
	state, err := s.readHubState()
	if err != nil {
		return err
	}
	if err := fn(&state); err != nil {
		return err
	}
	return s.writeHubState(state)
}

// HasActiveInvites reports whether at least one unexpired invite exists (including used invites until expiry).
func (s *Store) HasActiveInvites(now time.Time) (bool, error) {
	state, err := s.readHubState()
	if err != nil {
		return false, err
	}
	return len(pruneInvites(state.Invites, now)) > 0, nil
}

// LookupWorker finds an enrolled worker by its public key fingerprint in constant time.
func (s *Store) LookupWorker(fp string) (EnrolledWorker, bool, error) {
	state, err := s.readHubState()
	if err != nil {
		return EnrolledWorker{}, false, err
	}
	var found EnrolledWorker
	matched := false
	for _, w := range state.Workers {
		if EqualFingerprint(w.Fingerprint, fp) {
			found = w
			matched = true
		}
	}
	return found, matched, nil
}

// RemoveWorker deletes an enrolled worker from hub.json.
func (s *Store) RemoveWorker(name string) (bool, error) {
	removed := false
	err := s.update(func(state *HubState) error {
		before := len(state.Workers)
		state.Workers = slices.DeleteFunc(state.Workers, func(w EnrolledWorker) bool { return w.Name == name })
		removed = len(state.Workers) != before
		return nil
	})
	return removed, err
}

// Workers returns all enrolled pool workers sorted by name.
func (s *Store) Workers() ([]EnrolledWorker, error) {
	state, err := s.readHubState()
	return slices.Clone(state.Workers), err
}

func pruneInvites(invites []StoredInvite, now time.Time) []StoredInvite {
	return slices.DeleteFunc(slices.Clone(invites), func(inv StoredInvite) bool {
		return !now.Before(inv.Expires)
	})
}

func workerNameTaken(enrolled []EnrolledWorker, reserved []string, name string) bool {
	return slices.Contains(reserved, name) || slices.ContainsFunc(enrolled, func(w EnrolledWorker) bool { return w.Name == name })
}

// A connection to a removed listener may finish its handshake after a
// reconfiguration. Only an authenticated connection to a current address counts.
func (s *Store) connected(fp, local string) error {
	return s.update(func(state *HubState) error {
		for i, w := range state.Workers {
			if w.Fingerprint != fp {
				continue
			}
			if !matchesListenAddress(state.Addresses(), local) {
				return errors.New("hub no longer listens on this address")
			}
			state.Workers[i].NeedsAddress = false
			return nil
		}
		return ErrNotJoined
	})
}
