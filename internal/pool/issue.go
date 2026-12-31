package pool

import (
	"crypto/rand"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
)

// CreateInvite creates a single-use 10-minute invite. If listening is off, it selects a default private address.
func (s *Store) CreateInvite(name string, reserved []string, now time.Time) (token, listenAddr string, expires time.Time, err error) {
	invite, err := s.IssueInvite(name, reserved, now, false)
	return invite.Token, invite.Address, invite.Expires, err
}

type Invitation struct {
	ID, Token, Address string
	Expires            time.Time
}

// IssueInvite keeps receipt and secret independent. A terminal waits for
// this exact receipt, even when several owners created concurrent invites.
func (s *Store) IssueInvite(name string, reserved []string, now time.Time, privateOnly bool) (issued Invitation, err error) {
	if name != "" && !config.ValidName(name) {
		return issued, fmt.Errorf("%q is not a valid worker name", name)
	}
	err = s.update(func(state *HubState) error {
		key, err := LoadOrCreateKey(s.hubKeyPath(), "sparequeue-hub", true)
		if err != nil {
			return err
		}
		if name != "" && workerNameTaken(state.Workers, reserved, name) {
			return fmt.Errorf("worker %q already exists", name)
		}
		if state.Listen == "" {
			addr, err := DefaultPrivateAddress()
			if err != nil {
				return err
			}
			state.Listen, state.Public = addr, false
		}
		for _, address := range state.Addresses() {
			if privateOnly {
				if _, _, err := ValidateListen(address, false, false); err != nil {
					return errors.New("choose a private address with sq hub listen ADDRESS:PORT")
				}
			}
			if isWildcardListen(address) {
				return errors.New("cannot create an invite for a wildcard listen address; set a specific address with: sq hub listen ADDRESS:PORT")
			}
		}
		state.Invites = pruneInvites(state.Invites, now)
		if len(state.Invites) >= maxActiveInvites {
			return errors.New("too many active invites; wait for old ones to expire")
		}
		secret, hash, err := NewSecret()
		if err != nil {
			return err
		}
		issued.ID = rand.Text()
		issued.Expires = now.UTC().Add(InviteLifetime).Truncate(time.Second)
		state.Invites = append(state.Invites, StoredInvite{
			ID: issued.ID, Name: name, SecretHash: hash, Expires: issued.Expires,
		})
		issued.Address = state.Listen
		issued.Token, err = EncodeInvite(Invite{Address: state.Listen, Alternates: state.Alternates, Fingerprint: key.Fingerprint, Secret: secret})
		return err
	})
	return issued, err
}

// Only unnamed invites can take a suffix. The store lock covers selection
// and enrollment so two simultaneous joins cannot replace each other.
func unusedName(base string, workers []EnrolledWorker, reserved []string) string {
	if !config.ValidName(base) || !workerNameTaken(workers, reserved, base) {
		return base
	}
	used := make(map[string]bool, len(workers)+len(reserved))
	for _, w := range workers {
		used[w.Name] = true
	}
	for _, name := range reserved {
		used[name] = true
	}
	for i := 2; ; i++ {
		suffix := "-" + strconv.Itoa(i)
		name := strings.TrimRight(base[:min(len(base), 63-len(suffix))], "-") + suffix
		if !used[name] {
			return name
		}
	}
}
