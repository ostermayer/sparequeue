package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/transport"
)

func (c *command) workerGuardArgs(args []string) error {
	switch c.sub {
	case "accept":
		if len(args) < 2 || len(args) > 3 || !config.ValidName(args[0]) {
			return errors.New("use sq workers accept NAME CODE")
		}
		code, ok := pool.NormalizeJoinCode(strings.Join(args[1:], " "))
		if !ok {
			return errors.New("expected a 6-digit matching code")
		}
		c.name, c.message = args[0], code
		return nil
	case "refuse":
		if len(args) != 1 || !config.ValidName(args[0]) {
			return errors.New("use sq workers refuse NAME")
		}
		c.name = args[0]
		return nil
	}
	return fmt.Errorf("unknown hub action %q", c.sub)
}

func acceptPendingWorker(ctx context.Context, paths config.Paths, store *pool.Store, reserved []string, name, code string) (pool.EnrolledWorker, error) {
	w, err := hub.AskAcceptWorker(ctx, paths, name, code)
	if err == nil || !errors.Is(err, transport.ErrNotRunning) {
		return w, err
	}
	enrolled, _, err := store.AcceptPending(name, code, reserved, time.Now())
	return enrolled, err
}

func refusePendingWorker(ctx context.Context, paths config.Paths, store *pool.Store, name string) error {
	err := hub.AskRefuseWorker(ctx, paths, name)
	if err == nil || !errors.Is(err, transport.ErrNotRunning) {
		return err
	}
	ok, err := store.RefusePending(name, time.Now())
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no pending worker named %q", name)
	}
	return nil
}

// promptPendingApproval runs the interactive hub code check inside sq invite.
// Returns (done, err): done is true when the worker was approved, refused, or left waiting.
func promptPendingApproval(ctx context.Context, paths config.Paths, store *pool.Store, reserved []string, q *questions, p pool.PendingSummary, out io.Writer) (bool, error) {
	name := text.Line(p.Name)
	addr := text.Line(p.Address)
	if addr == "" {
		addr = "unknown address"
	}
	fmt.Fprintf(out, "%s from %s wants to join.\n", name, addr)
	for {
		if _, err := q.ignored(ctx); err != nil {
			return false, err
		}
		code, err := q.read(ctx, "Type the code that it shows (Enter to leave waiting):")
		if err != nil {
			return false, err
		}
		if q.extra {
			q.extra = false
			fmt.Fprintln(out, "Extra text was ignored.")
			continue
		}
		if code == "" {
			fmt.Fprintf(out, "Left %s waiting. Approve later with sq workers accept %s CODE or in sq ui.\n", name, name)
			return true, nil
		}
		w, err := acceptPendingWorker(ctx, paths, store, reserved, p.Name, code)
		if err == nil {
			fmt.Fprintf(out, "%s joined.\n", text.Line(w.Name))
			return true, nil
		}
		fmt.Fprintln(out, text.Line(err.Error()))
		if strings.Contains(err.Error(), "refused") || strings.Contains(err.Error(), "no pending") {
			return true, err
		}
	}
}

func promptUsedInviteAlert(ctx context.Context, paths config.Paths, store *pool.Store, q *questions, alert pool.UsedInviteAlert, out io.Writer) error {
	name := text.Line(alert.Name)
	addr := text.Line(alert.Address)
	if name == "" {
		name = "unknown worker"
	}
	if addr == "" {
		addr = "unknown address"
	}
	fmt.Fprintf(out, "Someone used this invite: %s from %s\n", name, addr)
	if alert.Name == "" {
		return nil
	}
	pending, err := store.Pending(time.Now())
	if err != nil {
		return err
	}
	isPending := false
	for _, p := range pending {
		if p.ID == alert.InviteID && p.Name == alert.Name {
			isPending = true
			break
		}
	}
	if !isPending {
		return nil
	}
	refuse, err := q.confirm(ctx, fmt.Sprintf("Refuse %s?", name), false)
	if err != nil || !refuse {
		return err
	}
	if err := refusePendingWorker(ctx, paths, store, alert.Name); err != nil {
		return err
	}
	fmt.Fprintf(out, "Refused %s.\n", name)
	return nil
}

func showPendingCode(out io.Writer, code string) {
	fmt.Fprintf(out, "Type this code on your hub: %s\n", pool.FormatJoinCode(code))
	fmt.Fprintln(out, "If your hub doesn't show this computer, stop: the invite came from another hub.")
	fmt.Fprintln(out, "Waiting for approval on the hub... Ctrl-C stops waiting.")
}

func resumePendingJoin(ctx context.Context, p config.Paths, store *pool.Store, q *questions, out io.Writer) (bool, error) {
	pend, err := store.LoadPendingInfo()
	if err != nil {
		return false, nil
	}
	fmt.Fprintf(out, "Pending join for %s as %s.\n", text.Line(pend.HubAddress), text.Line(pend.WorkerName))
	showPendingCode(out, pend.Code)
	resume, err := q.confirm(ctx, "Continue waiting for approval?", true)
	if err != nil {
		return true, err
	}
	if resume {
		joined, err := waitForApproval(ctx, p, out)
		if err != nil {
			return true, err
		}
		fmt.Fprintf(out, "Joined as %s.\n", text.Line(joined.WorkerName))
		cfg, err := localConfig(p)
		if err != nil {
			return true, err
		}
		return true, startWorker(ctx, p, *cfg.Worker, out, true)
	}
	cancel, err := q.confirm(ctx, "Discard this pending request and paste a new invite?", false)
	if err != nil || !cancel {
		return true, err
	}
	_ = store.RemovePendingJoin()
	return false, nil
}

// preferNetworkChoices shows one line per network interface: IPv4 first, IPv6 only if no IPv4 exists.
func preferNetworkChoices(all []pool.Network) []pool.Network {
	var v4, v6 []pool.Network
	seen4, seen6 := map[string]bool{}, map[string]bool{}
	for _, n := range all {
		host, _, _ := strings.Cut(n.Address, ":")
		if strings.HasPrefix(n.Address, "[") {
			if !seen6[n.Interface] {
				seen6[n.Interface] = true
				v6 = append(v6, n)
			}
		} else if host != "" && !seen4[n.Interface] {
			seen4[n.Interface] = true
			v4 = append(v4, n)
		}
	}
	if len(v4) > 0 {
		return v4
	}
	return v6
}
