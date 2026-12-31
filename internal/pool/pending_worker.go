package pool

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
)

// AcceptPending checks code in constant time and atomically moves name from Pending to Workers.
func (s *Store) AcceptPending(name, code string, reserved []string, now time.Time) (EnrolledWorker, int, error) {
	lock, err := s.lockWait()
	if err != nil {
		return EnrolledWorker{}, 0, err
	}
	defer lock.Close()
	state, err := s.readHubState()
	if err != nil {
		return EnrolledWorker{}, 0, err
	}
	changed := prunePendingAndMarks(&state, now)
	idx := slices.IndexFunc(state.Pending, func(p PendingWorker) bool { return p.Name == name })
	if idx < 0 {
		if changed {
			_ = s.writeHubState(state)
		}
		return EnrolledWorker{}, 0, fmt.Errorf("no pending worker named %q", name)
	}
	p := state.Pending[idx]
	if !matchCodeHash(code, p.CodeHash) {
		p.TriesLeft--
		if p.TriesLeft <= 0 {
			state.Pending = slices.Delete(state.Pending, idx, idx+1)
			state.Refused = append(state.Refused, PendingMark{Fingerprint: p.Fingerprint, Expires: p.Expires})
			clearInviteUsedAlert(state.Invites, p.ID)
			_ = s.writeHubState(state)
			return EnrolledWorker{}, 0, ErrCodeRefused
		}
		state.Pending[idx] = p
		_ = s.writeHubState(state)
		word := "tries"
		if p.TriesLeft == 1 {
			word = "try"
		}
		return EnrolledWorker{}, p.TriesLeft, fmt.Errorf("wrong code, %d %s left", p.TriesLeft, word)
	}
	if !config.ValidName(p.Name) || workerNameTaken(state.Workers, reserved, p.Name) {
		return EnrolledWorker{}, 0, fmt.Errorf("worker name %q is no longer available", p.Name)
	}
	for _, w := range state.Workers {
		if EqualFingerprint(w.Fingerprint, p.Fingerprint) {
			return EnrolledWorker{}, 0, errors.New("worker key is already enrolled")
		}
	}
	state.Pending = slices.Delete(state.Pending, idx, idx+1)
	enrolled := EnrolledWorker{
		Name:        p.Name,
		InviteID:    p.ID,
		PublicKey:   p.PublicKey,
		Fingerprint: p.Fingerprint,
		Slots:       1,
		Joined:      now.UTC().Truncate(time.Second),
	}
	state.Workers = append(state.Workers, enrolled)
	slices.SortFunc(state.Workers, func(a, b EnrolledWorker) int { return strings.Compare(a.Name, b.Name) })
	if err := s.writeHubState(state); err != nil {
		return EnrolledWorker{}, 0, err
	}
	return enrolled, 0, nil
}

// RefusePending removes a pending worker and records a 1-hour refused mark.
func (s *Store) RefusePending(name string, now time.Time) (bool, error) {
	refused := false
	err := s.update(func(state *HubState) error {
		prunePendingAndMarks(state, now)
		idx := slices.IndexFunc(state.Pending, func(p PendingWorker) bool { return p.Name == name })
		if idx < 0 {
			return nil
		}
		p := state.Pending[idx]
		state.Pending = slices.Delete(state.Pending, idx, idx+1)
		state.Refused = append(state.Refused, PendingMark{Fingerprint: p.Fingerprint, Expires: p.Expires})
		clearInviteUsedAlert(state.Invites, p.ID)
		refused = true
		return nil
	})
	return refused, err
}

func clearInviteUsedAlert(invites []StoredInvite, id string) {
	for i := range invites {
		if invites[i].ID == id {
			invites[i].UsedAlert = false
		}
	}
}

// Pending returns all non-expired pending workers without exposing code hashes.
func (s *Store) Pending(now time.Time) ([]PendingSummary, error) {
	state, err := s.readHubState()
	if err != nil {
		return nil, err
	}
	var out []PendingSummary
	for _, p := range state.Pending {
		if now.Before(p.Expires) {
			out = append(out, p.summary())
		}
	}
	return out, nil
}

// UsedAlerts returns alerts for invites that saw a second join attempt.
func (s *Store) UsedAlerts(now time.Time) ([]UsedInviteAlert, error) {
	state, err := s.readHubState()
	if err != nil {
		return nil, err
	}
	var out []UsedInviteAlert
	for _, inv := range pruneInvites(state.Invites, now) {
		if inv.Used && inv.UsedAlert {
			out = append(out, UsedInviteAlert{InviteID: inv.ID, Name: inv.UsedBy, Address: inv.UsedFrom})
		}
	}
	return out, nil
}

// PendingStatus looks up fp under pool.lock for ALPNPending polling.
// Returns status in {"approved", "pending", "refused", "unknown"}.
func (s *Store) PendingStatus(fp string, now time.Time) (status, name string, err error) {
	lock, err := s.lockWait()
	if err != nil {
		return "unknown", "", err
	}
	defer lock.Close()
	state, err := s.readHubState()
	if err != nil {
		return "unknown", "", err
	}
	if prunePendingAndMarks(&state, now) {
		_ = s.writeHubState(state)
	}
	st, wname := pendingStatusFromState(state, fp, now)
	return st, wname, nil
}

// PendingStatusReadOnly checks fp without acquiring pool.lock for TLS pre-auth checks.
func (s *Store) PendingStatusReadOnly(fp string, now time.Time) (status, name string, err error) {
	state, err := s.readHubState()
	if err != nil {
		return "unknown", "", err
	}
	st, wname := pendingStatusFromState(state, fp, now)
	return st, wname, nil
}

func pendingStatusFromState(state HubState, fp string, now time.Time) (status, name string) {
	for _, w := range state.Workers {
		if EqualFingerprint(w.Fingerprint, fp) {
			return "approved", w.Name
		}
	}
	for _, p := range state.Pending {
		if EqualFingerprint(p.Fingerprint, fp) {
			if now.Before(p.Expires) {
				return "pending", p.Name
			}
			if now.Before(p.Expires.Add(PendingLifetime)) {
				return "refused", ""
			}
		}
	}
	for _, m := range state.Refused {
		if EqualFingerprint(m.Fingerprint, fp) && now.Before(m.Expires) {
			return "refused", ""
		}
	}
	return "unknown", ""
}

// PendingJoin is persisted on the worker in STATE/pool/pending.json (mode 0600) until approved.
type PendingJoin struct {
	Alternates     []string  `json:"alternates,omitempty"`
	HubAddress     string    `json:"hub_address"`
	HubFingerprint string    `json:"hub_fingerprint"`
	WorkerName     string    `json:"worker_name"`
	Code           string    `json:"code"`
	Created        time.Time `json:"created"`
}

func (s *Store) pendingPath() string    { return filepath.Join(s.dir, "pending.json") }
func (s *Store) pendingKeyPath() string { return filepath.Join(s.dir, "pending-key.pem") }

// SavePendingJoin persists the worker's pending key and state in separate mode-0600 files.
func (s *Store) SavePendingJoin(key *Key, p PendingJoin) error {
	lock, err := s.lockWait()
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := writeKey(s.pendingKeyPath(), key.Private); err != nil {
		return err
	}
	if err := files.WriteJSON(s.pendingPath(), p); err != nil {
		_ = os.Remove(s.pendingKeyPath())
		return err
	}
	return nil
}

// LoadPendingJoin reads pending.json and pending-key.pem together under pool.lock.
func (s *Store) LoadPendingJoin() (PendingJoin, *Key, error) {
	lock, err := s.lockWait()
	if err != nil {
		return PendingJoin{}, nil, err
	}
	defer lock.Close()
	p, err := s.readPendingJoin()
	if err != nil {
		return PendingJoin{}, nil, err
	}
	key, err := LoadKey(s.pendingKeyPath(), "sparequeue-worker", false)
	if err != nil {
		return PendingJoin{}, nil, err
	}
	return p, key, nil
}

// LoadPendingInfo reads pending.json without loading the private key.
func (s *Store) LoadPendingInfo() (PendingJoin, error) {
	lock, err := s.lockWait()
	if err != nil {
		return PendingJoin{}, err
	}
	defer lock.Close()
	return s.readPendingJoin()
}

func (s *Store) readPendingJoin() (PendingJoin, error) {
	var p PendingJoin
	data, err := os.ReadFile(s.pendingPath())
	if errors.Is(err, os.ErrNotExist) {
		return PendingJoin{}, ErrNoPending
	}
	if err != nil {
		return PendingJoin{}, err
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return PendingJoin{}, fmt.Errorf("%s: %w", s.pendingPath(), err)
	}
	return p, nil
}

// RemovePendingJoin removes pending.json and pending-key.pem on refusal or leave.
func (s *Store) RemovePendingJoin() error {
	return s.removePending(nil, "")
}

// PromotePendingToJoined atomically writes worker-key.pem + joined.json after hub approval.
func (s *Store) PromotePendingToJoined(finalName string, now time.Time) (Joined, error) {
	return s.promotePending(nil, "", finalName, now)
}
