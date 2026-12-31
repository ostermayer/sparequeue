package pool

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"slices"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
)

const (
	PendingLifetime   = time.Hour
	MaxPendingWorkers = 8
	MaxCodeTries      = 3
)

var (
	ErrInviteUsed  = errors.New("this invite was already used; check your hub")
	ErrJoinRefused = errors.New("the hub refused this join request")
	ErrJoinUnknown = errors.New("the hub no longer knows this join request")
	ErrCodeRefused = errors.New("wrong code; join request refused after 3 tries")
	ErrNoPending   = errors.New("no pending join request")
)

// PendingWorker is stored inside HubState in hub.json.
// CodeHash is never exposed outside internal/pool.
type PendingWorker struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	PublicKey   string    `json:"public_key"`
	Fingerprint string    `json:"fingerprint"`
	Address     string    `json:"address,omitempty"`
	CodeHash    string    `json:"code_hash"`
	TriesLeft   int       `json:"tries_left"`
	Created     time.Time `json:"created"`
	Expires     time.Time `json:"expires"`
}

// PendingSummary is the safe public view of a pending worker (never contains the code or hash).
type PendingSummary struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Address   string    `json:"address,omitempty"`
	TriesLeft int       `json:"tries_left"`
	Created   time.Time `json:"created"`
	Expires   time.Time `json:"expires"`
}

// PendingMark records a refused or expired pending fingerprint until its 1-hour expiry.
type PendingMark struct {
	Fingerprint string    `json:"fingerprint"`
	Expires     time.Time `json:"expires"`
}

// UsedInviteAlert reports that a second join attempt hit an already-used invite.
type UsedInviteAlert struct {
	InviteID string `json:"invite_id"`
	Name     string `json:"name,omitempty"`
	Address  string `json:"address,omitempty"`
}

func (p PendingWorker) summary() PendingSummary {
	return PendingSummary{
		ID: p.ID, Name: p.Name, Address: p.Address,
		TriesLeft: p.TriesLeft, Created: p.Created, Expires: p.Expires,
	}
}

func prunePendingAndMarks(state *HubState, now time.Time) bool {
	changed := false
	var keepMarks []PendingMark
	for _, m := range state.Refused {
		if now.Before(m.Expires) {
			keepMarks = append(keepMarks, m)
		} else {
			changed = true
		}
	}
	var keepPending []PendingWorker
	for _, p := range state.Pending {
		if now.Before(p.Expires) {
			keepPending = append(keepPending, p)
		} else {
			keepMarks = append(keepMarks, PendingMark{Fingerprint: p.Fingerprint, Expires: p.Expires.Add(PendingLifetime)})
			changed = true
		}
	}
	state.Pending = keepPending
	state.Refused = keepMarks
	return changed
}

// BurnInvite checks secret in constant time, burns it atomically, and never lets it be redeemed again.
func (s *Store) BurnInvite(secret, requestedName, remoteIP string, now time.Time) (StoredInvite, error) {
	inv, _, err := s.burnInvite(secret, requestedName, remoteIP, now)
	return inv, err
}

// burnInvite reports firstAlert=true only on the first replay of an already-used invite.
// Wrong secrets never revoke other open invites because the 256-bit secret cannot be guessed.
func (s *Store) burnInvite(secret, requestedName, remoteIP string, now time.Time) (StoredInvite, bool, error) {
	lock, err := s.lockWait()
	if err != nil {
		return StoredInvite{}, false, err
	}
	defer lock.Close()
	state, err := s.readHubState()
	if err != nil {
		return StoredInvite{}, false, err
	}
	prunePendingAndMarks(&state, now)
	active := pruneInvites(state.Invites, now)
	matched := -1
	for i := range active {
		if MatchSecretHash(secret, active[i].SecretHash) {
			matched = i
		}
	}
	if matched < 0 {
		return StoredInvite{}, false, ErrInviteRefused
	}
	inv := active[matched]
	if inv.Used {
		firstAlert := !inv.UsedAlert
		if firstAlert {
			active[matched].UsedAlert = true
			state.Invites = active
			_ = s.writeHubState(state)
		}
		return active[matched], firstAlert, ErrInviteUsed
	}
	if len(state.Pending) >= MaxPendingWorkers {
		return StoredInvite{}, false, ErrInviteRefused
	}
	active[matched].Used = true
	active[matched].UsedFrom = remoteIP
	state.Invites = active
	if err := s.writeHubState(state); err != nil {
		return StoredInvite{}, false, err
	}
	return active[matched], false, nil
}

// burnRefreshConnected verifies and burns an active invite for an enrolled worker
// refreshing its hub address on a currently active listener address.
func (s *Store) burnRefreshConnected(secret, fp, name, local, remoteIP string, now time.Time) (StoredInvite, bool, error) {
	lock, err := s.lockWait()
	if err != nil {
		return StoredInvite{}, false, err
	}
	defer lock.Close()
	state, err := s.readHubState()
	if err != nil {
		return StoredInvite{}, false, err
	}
	wIdx := slices.IndexFunc(state.Workers, func(w EnrolledWorker) bool {
		return EqualFingerprint(w.Fingerprint, fp) && w.Name == name
	})
	if wIdx < 0 {
		return StoredInvite{}, false, ErrNotJoined
	}
	if !matchesListenAddress(state.Addresses(), local) {
		return StoredInvite{}, false, errors.New("hub no longer listens on this address")
	}
	active := pruneInvites(state.Invites, now)
	matched := -1
	for i := range active {
		if MatchSecretHash(secret, active[i].SecretHash) {
			matched = i
		}
	}
	if matched < 0 {
		return StoredInvite{}, false, ErrInviteRefused
	}
	inv := active[matched]
	if inv.Used {
		firstAlert := !inv.UsedAlert
		if firstAlert {
			active[matched].UsedAlert = true
			state.Invites = active
			_ = s.writeHubState(state)
		}
		return active[matched], firstAlert, ErrInviteUsed
	}
	if inv.Name != "" && inv.Name != name {
		return StoredInvite{}, false, ErrInviteRefused
	}
	active[matched].Used = true
	active[matched].UsedBy = name
	active[matched].UsedFrom = remoteIP
	state.Invites = active
	state.Workers[wIdx].NeedsAddress = false
	state.Workers[wIdx].InviteID = active[matched].ID // sq invite waits for this
	if err := s.writeHubState(state); err != nil {
		return StoredInvite{}, false, err
	}
	return active[matched], false, nil
}

// AddPending stores a verified pending worker in hub.json after nonceW matches commit.
func (s *Store) AddPending(inv StoredInvite, requestedName, remoteIP string, pub ed25519.PublicKey, code string, reserved []string, now time.Time) (PendingWorker, error) {
	fp, err := PublicKeyFingerprint(pub)
	if err != nil {
		return PendingWorker{}, ErrInviteRefused
	}
	lock, err := s.lockWait()
	if err != nil {
		return PendingWorker{}, err
	}
	defer lock.Close()
	state, err := s.readHubState()
	if err != nil {
		return PendingWorker{}, err
	}
	prunePendingAndMarks(&state, now)
	if len(state.Pending) >= MaxPendingWorkers {
		return PendingWorker{}, ErrInviteRefused
	}
	for _, w := range state.Workers {
		if EqualFingerprint(w.Fingerprint, fp) {
			return PendingWorker{}, ErrInviteRefused
		}
	}
	for _, p := range state.Pending {
		if EqualFingerprint(p.Fingerprint, fp) {
			return PendingWorker{}, ErrInviteRefused
		}
	}
	name := inv.Name
	if name == "" {
		name = unusedPendingName(requestedName, state.Workers, state.Pending, reserved)
	}
	if !config.ValidName(name) || pendingOrEnrolledNameTaken(state.Workers, state.Pending, reserved, name) {
		return PendingWorker{}, ErrInviteRefused
	}
	pending := PendingWorker{
		ID:          inv.ID,
		Name:        name,
		PublicKey:   base64.StdEncoding.EncodeToString(pub),
		Fingerprint: fp,
		Address:     remoteIP,
		CodeHash:    HashSecret(code),
		TriesLeft:   MaxCodeTries,
		Created:     now.UTC().Truncate(time.Second),
		Expires:     now.UTC().Add(PendingLifetime).Truncate(time.Second),
	}
	state.Pending = append(state.Pending, pending)
	for i := range state.Invites {
		if state.Invites[i].ID == inv.ID {
			state.Invites[i].UsedBy = name
			state.Invites[i].UsedAlert = false
		}
	}
	if err := s.writeHubState(state); err != nil {
		return PendingWorker{}, err
	}
	return pending, nil
}

func pendingOrEnrolledNameTaken(enrolled []EnrolledWorker, pending []PendingWorker, reserved []string, name string) bool {
	return workerNameTaken(enrolled, reserved, name) || slices.ContainsFunc(pending, func(p PendingWorker) bool { return p.Name == name })
}

func unusedPendingName(base string, workers []EnrolledWorker, pending []PendingWorker, reserved []string) string {
	extra := make([]string, 0, len(reserved)+len(pending))
	extra = append(extra, reserved...)
	for _, p := range pending {
		extra = append(extra, p.Name)
	}
	return unusedName(base, workers, extra)
}
