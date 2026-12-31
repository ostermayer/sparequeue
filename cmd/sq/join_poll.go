package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/worker"
)

const hubUnreachableNotice = "Can't reach the hub. Trying again."

func joinedAfterPending(stateDir, wantFP string) (pool.Joined, bool) {
	store, err := pool.Open(stateDir)
	if err != nil {
		return pool.Joined{}, false
	}
	j, err := store.LoadJoined()
	if err != nil {
		return pool.Joined{}, false
	}
	if wantFP != "" && !pool.EqualFingerprint(j.HubFingerprint, wantFP) {
		return pool.Joined{}, false
	}
	return j, true
}

func unrecoverableJoinPollErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, pool.ErrJoinRefused) || errors.Is(err, pool.ErrJoinUnknown) ||
		errors.Is(err, pool.ErrNoPending) || errors.Is(err, pool.ErrPendingChanged) ||
		errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
		return true
	}
	msg := err.Error()
	for _, needle := range []string{
		pool.ErrJoinRefused.Error(),
		pool.ErrJoinUnknown.Error(),
		pool.ErrNoPending.Error(),
		pool.ErrPendingChanged.Error(),
		"invalid worker name",
		"fingerprint does not match",
		"hub key is invalid",
		"pending.json:",
		"pending-key.pem",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

func approvalPollStep(ctx context.Context, paths config.Paths, wantFP string, out io.Writer, failures *int) (done bool, joined pool.Joined, err error) {
	st, j, perr := pollJoinControl(ctx, paths)
	switch st {
	case "approved":
		*failures = 0
		return true, j, nil
	case "refused":
		*failures = 0
		fmt.Fprintln(out, "The hub refused this join request. Local join state removed.")
		return true, pool.Joined{}, pool.ErrJoinRefused
	case "unknown":
		*failures = 0
		return true, pool.Joined{}, pool.ErrJoinUnknown
	case "pending":
		*failures = 0
		return false, pool.Joined{}, nil
	}
	if perr == nil {
		return false, pool.Joined{}, nil
	}
	if errors.Is(perr, pool.ErrNoPending) || strings.Contains(perr.Error(), pool.ErrNoPending.Error()) {
		if j, ok := joinedAfterPending(paths.State, wantFP); ok {
			return true, j, nil
		}
		return true, pool.Joined{}, pool.ErrNoPending
	}
	if unrecoverableJoinPollErr(perr) {
		return true, pool.Joined{}, perr
	}
	*failures++
	if *failures == 3 {
		fmt.Fprintln(out, hubUnreachableNotice)
	}
	return false, pool.Joined{}, nil
}

func waitForApproval(ctx context.Context, paths config.Paths, out io.Writer) (pool.Joined, error) {
	wantFP := ""
	if store, err := pool.Open(paths.State); err == nil {
		if pend, err := store.LoadPendingInfo(); err == nil {
			wantFP = pend.HubFingerprint
		}
	}
	started, failures := time.Now(), 0
	for {
		if done, j, err := approvalPollStep(ctx, paths, wantFP, out, &failures); done {
			return j, err
		}
		if ctx.Err() != nil {
			fmt.Fprintln(out, "Stopped waiting. Run sq join again to resume waiting for approval.")
			return pool.Joined{}, ctx.Err()
		}
		delay := 2 * time.Second
		if time.Since(started) >= time.Minute {
			delay = 10 * time.Second
		}
		select {
		case <-ctx.Done():
			fmt.Fprintln(out, "Stopped waiting. Run sq join again to resume waiting for approval.")
			return pool.Joined{}, ctx.Err()
		case <-time.After(delay):
		}
	}
}

func pollJoinControl(ctx context.Context, paths config.Paths) (string, pool.Joined, error) {
	var resp struct {
		Status string       `json:"status"`
		Joined *pool.Joined `json:"joined,omitempty"`
	}
	err := worker.Post(ctx, paths, "/join/poll", nil, &resp)
	if err == nil {
		if resp.Status == "approved" && resp.Joined != nil {
			return "approved", *resp.Joined, nil
		}
		return resp.Status, pool.Joined{}, nil
	}
	if errors.Is(err, transport.ErrNotRunning) {
		return pool.PollPending(ctx, paths.State)
	}
	msg := err.Error()
	if strings.Contains(msg, pool.ErrJoinRefused.Error()) {
		return "refused", pool.Joined{}, pool.ErrJoinRefused
	}
	if strings.Contains(msg, pool.ErrJoinUnknown.Error()) {
		return "unknown", pool.Joined{}, pool.ErrJoinUnknown
	}
	return "", pool.Joined{}, err
}
