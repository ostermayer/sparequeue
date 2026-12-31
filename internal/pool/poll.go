package pool

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
)

// ErrPendingChanged reports that pending.json changed while an approval poll was in flight.
var ErrPendingChanged = errors.New("pending join request changed")

// PollPending makes one short mTLS connection on ALPNPending to check approval status.
func PollPending(ctx context.Context, stateDir string) (string, Joined, error) {
	store, err := Open(stateDir)
	if err != nil {
		return "", Joined{}, err
	}
	p, key, err := store.LoadPendingJoin()
	if err != nil {
		return "", Joined{}, err
	}
	conn, _, err := dialRoutes(ctx, p.HubAddress, p.Alternates, pinnedHubConfig(p.HubFingerprint, ALPNPending, &key.Cert))
	if err != nil {
		var tlsAlert tls.AlertError
		if errors.As(err, &tlsAlert) || strings.Contains(err.Error(), "tls:") || strings.Contains(err.Error(), "remote error:") {
			return "unknown", Joined{}, ErrJoinUnknown
		}
		return "", Joined{}, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(defaultJoinTimeout))
	line, err := readLineLimited(conn, maxJoinBytes)
	if err != nil {
		var tlsAlert tls.AlertError
		if errors.As(err, &tlsAlert) || strings.Contains(err.Error(), "tls:") || strings.Contains(err.Error(), "remote error:") {
			return "unknown", Joined{}, ErrJoinUnknown
		}
		return "", Joined{}, err
	}
	var resp joinResponse
	if err := decodeStrictJSON(line, &resp); err != nil {
		return "", Joined{}, ErrJoinRefused
	}
	switch resp.Status {
	case "approved":
		if !config.ValidName(resp.Name) {
			return "", Joined{}, errors.New("invalid worker name from hub")
		}
		j, err := store.promoteMatchingPending(p, key.Fingerprint, resp.Name, time.Now())
		if err != nil {
			return "", Joined{}, err
		}
		return "approved", j, nil
	case "pending":
		return "pending", Joined{}, nil
	case "refused":
		if err := store.removeMatchingPending(p, key.Fingerprint); err != nil {
			return "", Joined{}, err
		}
		return "refused", Joined{}, ErrJoinRefused
	default:
		return "unknown", Joined{}, ErrJoinUnknown
	}
}

func (s *Store) pendingMatchesLocked(want PendingJoin, wantFP string) (PendingJoin, []byte, error) {
	cur, err := s.readPendingJoin()
	if err != nil {
		return PendingJoin{}, nil, err
	}
	if cur.HubFingerprint != want.HubFingerprint || cur.WorkerName != want.WorkerName || cur.Code != want.Code || !cur.Created.Equal(want.Created) {
		return PendingJoin{}, nil, ErrPendingChanged
	}
	keyData, err := readPrivateKeyFile(s.pendingKeyPath())
	if err != nil {
		return PendingJoin{}, nil, err
	}
	priv, err := parsePrivateKeyPEM(keyData)
	if err != nil {
		return PendingJoin{}, nil, err
	}
	curKey, err := buildKey(priv, "sparequeue-worker", false)
	if err != nil || !EqualFingerprint(curKey.Fingerprint, wantFP) {
		return PendingJoin{}, nil, ErrPendingChanged
	}
	return cur, keyData, nil
}

func (s *Store) promoteMatchingPending(want PendingJoin, wantFP, finalName string, now time.Time) (Joined, error) {
	return s.promotePending(&want, wantFP, finalName, now)
}

func (s *Store) removeMatchingPending(want PendingJoin, wantFP string) error {
	return s.removePending(&want, wantFP)
}

func (s *Store) promotePending(match *PendingJoin, wantFP, finalName string, now time.Time) (Joined, error) {
	if !config.ValidName(finalName) {
		return Joined{}, fmt.Errorf("invalid worker name %q from hub", finalName)
	}
	lock, err := s.lockWait()
	if err != nil {
		return Joined{}, err
	}
	defer lock.Close()
	var p PendingJoin
	var keyData []byte
	if match != nil {
		p, keyData, err = s.pendingMatchesLocked(*match, wantFP)
	} else {
		p, err = s.readPendingJoin()
		if err == nil {
			keyData, err = readPrivateKeyFile(s.pendingKeyPath())
		}
	}
	if err != nil {
		return Joined{}, err
	}
	joined := Joined{
		HubAddress:     p.HubAddress,
		Alternates:     slices.Clone(p.Alternates),
		HubFingerprint: p.HubFingerprint,
		WorkerName:     finalName,
		Joined:         now.UTC().Truncate(time.Second),
	}
	if err := files.Write(s.workerKeyPath(), keyData); err != nil {
		return Joined{}, err
	}
	if err := files.WriteJSON(s.joinedPath(), joined); err != nil {
		_ = os.Remove(s.workerKeyPath())
		return Joined{}, err
	}
	_ = os.Remove(s.pendingPath())
	_ = os.Remove(s.pendingKeyPath())
	return joined, nil
}

func (s *Store) removePending(match *PendingJoin, wantFP string) error {
	lock, err := s.lockWait()
	if err != nil {
		return err
	}
	defer lock.Close()
	if match != nil {
		if _, _, err := s.pendingMatchesLocked(*match, wantFP); err != nil {
			return err
		}
	}
	err1 := os.Remove(s.pendingPath())
	if errors.Is(err1, os.ErrNotExist) {
		err1 = nil
	}
	err2 := os.Remove(s.pendingKeyPath())
	if errors.Is(err2, os.ErrNotExist) {
		err2 = nil
	}
	return errors.Join(err1, err2)
}

// WaitApproval polls the hub every 2 seconds (then every 10 seconds after 1 minute) until approved,
// refused, unknown, or ctx is cancelled.
func WaitApproval(ctx context.Context, stateDir string) (Joined, error) {
	started := time.Now()
	for {
		st, j, err := PollPending(ctx, stateDir)
		switch st {
		case "approved":
			return j, nil
		case "refused", "unknown":
			return Joined{}, err
		}
		if ctx.Err() != nil {
			return Joined{}, ctx.Err()
		}
		delay := 2 * time.Second
		if time.Since(started) >= time.Minute {
			delay = 10 * time.Second
		}
		select {
		case <-ctx.Done():
			return Joined{}, ctx.Err()
		case <-time.After(delay):
		}
	}
}
