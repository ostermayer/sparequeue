package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/worker"
)

func (c command) runPoolHub(ctx context.Context, paths config.Paths, cfg *config.Config, out io.Writer) error {
	store, err := pool.Open(paths.State)
	if err != nil {
		return err
	}
	var reserved []string
	if cfg != nil && cfg.Hub != nil {
		for _, w := range cfg.Hub.Workers {
			reserved = append(reserved, w.Name)
		}
	}
	switch c.sub {
	case "listen":
		if c.address == "off" {
			if err := store.SetListen("", false); err != nil {
				return err
			}
			if err := ignoreNotRunning(hub.AskReloadPool(ctx, paths)); err != nil {
				return err
			}
			_, err = fmt.Fprintln(out, "Pool listener disabled.")
			return err
		}
		for _, address := range c.values {
			_, public, err := pool.ValidateListen(address, c.public, false)
			if err != nil {
				return err
			}
			if public {
				fmt.Fprintf(out, "Warning: anyone who reaches %s can attempt a join.\n", address)
			}
		}
		if err := store.SetAddresses(c.values, c.public); err != nil {
			return err
		}
		if err := ignoreNotRunning(hub.AskReloadPool(ctx, paths)); err != nil {
			return err
		}
		fmt.Fprintln(out, "Hub addresses:", strings.Join(c.values, ", "))
		return addressHint(paths, out)

	case "workers":
		enrolled, err := store.Workers()
		if err != nil {
			return err
		}
		pending, err := store.Pending(time.Now())
		if err != nil {
			return err
		}
		if len(reserved) == 0 && len(enrolled) == 0 && len(pending) == 0 {
			_, err := fmt.Fprintln(out, "Add a worker with sq invite.")
			return err
		}
		w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		if len(reserved) > 0 || len(enrolled) > 0 {
			fmt.Fprintln(w, "WORKER\tSOURCE\tKEY\tJOINED")
			for _, name := range reserved {
				fmt.Fprintf(w, "%s\tconfig\t-\t-\n", name)
			}
			for _, one := range enrolled {
				shortKey := one.Fingerprint
				if len(shortKey) > 16 {
					shortKey = shortKey[:16]
				}
				fmt.Fprintf(w, "%s\tpool\t%s\t%s\n", one.Name, shortKey, one.Joined.Format(time.RFC3339))
			}
		}
		if len(pending) > 0 {
			if len(reserved) > 0 || len(enrolled) > 0 {
				fmt.Fprintln(w)
			}
			fmt.Fprintln(w, "PENDING\tADDRESS\tTRIES\tEXPIRES")
			for _, one := range pending {
				addr := text.Line(one.Address)
				if addr == "" {
					addr = "-"
				}
				fmt.Fprintf(w, "%s\t%s\t%d\t%s\n", text.Line(one.Name), addr, one.TriesLeft, one.Expires.Format(time.RFC3339))
			}
		}
		return w.Flush()

	case "accept":
		enrolled, err := acceptPendingWorker(ctx, paths, store, reserved, c.name, c.message)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "Approved worker %s. It will see the code of the jobs it claims.\n", text.Line(enrolled.Name))
		return err

	case "refuse":
		if err := refusePendingWorker(ctx, paths, store, c.name); err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "Refused pending worker %s.\n", text.Line(c.name))
		return err

	case "models":
		if slices.Contains(reserved, c.name) {
			return fmt.Errorf("worker %q belongs to config.json; set its models there", c.name)
		}
		if err := store.SetWorkerModels(c.name, c.values); err != nil {
			return err
		}
		if len(c.values) == 0 {
			_, err = fmt.Fprintf(out, "Cleared pinned models for worker %s.\n", c.name)
			return err
		}
		_, err = fmt.Fprintf(out, "Pinned worker %s to models: %s\n", c.name, strings.Join(c.values, ", "))
		return err

	case "remove":
		removed, err := store.RemoveWorker(c.name)
		if err != nil {
			return err
		}
		if err := ignoreNotRunning(hub.AskRemoveWorker(ctx, paths, c.name)); err != nil {
			return err
		}
		if !removed {
			return fmt.Errorf("there is no joined worker %q", c.name)
		}
		_, err = fmt.Fprintf(out, "Removed worker %s. Its connection is closed and its jobs return to the queue.\n", c.name)
		return err
	case "resume":
		if err := hub.AskResumeWorker(ctx, paths, c.name); err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "Resumed worker %s. It will take jobs again.\n", c.name)
		return err
	}
	return fmt.Errorf("unknown hub action %q", c.sub)
}

func (c command) runJoin(ctx context.Context, paths config.Paths, cfg *config.Config, in io.Reader, out io.Writer) error {
	raw, err := io.ReadAll(io.LimitReader(in, pool.MaxInviteBytes+65))
	if err != nil {
		return err
	}
	if len(raw) > pool.MaxInviteBytes+64 {
		return errors.New("invite too long")
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return errors.New("paste an invite token on standard input")
	}
	desired := c.name
	if desired == "" && cfg != nil && cfg.Worker != nil {
		desired = cfg.Worker.Name
	}
	refresh := false
	if paths.Config != "" || c.script {
		inv, err := pool.ParseInvite(token)
		if err != nil {
			return errors.New("paste the complete invite into sq join")
		}
		if nonPriv, addrs := pool.InviteNeedsPublicConfirm(inv); nonPriv && c.script && !c.public {
			return fmt.Errorf("hub address %s is not on a private network; confirm it and pass --public to sq join -", text.Line(strings.Join(addrs, ", ")))
		}
	}
	if paths.Config != "" {
		store, err := pool.Open(paths.State)
		if err != nil {
			return err
		}
		_, e := store.LoadJoined()
		refresh = e == nil
		if e != nil && !errors.Is(e, pool.ErrNotJoined) {
			return e
		}
		if _, err := addRole(paths, "worker"); err != nil {
			return err
		}
	}
	res, err := redeem(ctx, paths, token, desired, c.public)
	if err != nil {
		if strings.Contains(err.Error(), "not on a private network") {
			return err
		}
		if strings.Contains(err.Error(), pool.ErrInviteUsed.Error()) {
			return pool.ErrInviteUsed
		}
		if strings.Contains(err.Error(), "The connection broke") {
			return errors.New("The connection broke. Ask for a new invite.")
		}
		if strings.Contains(err.Error(), "fingerprint") || strings.Contains(err.Error(), "key differs") {
			return errors.New("hub key mismatch, confirm the address and key with the owner before running sq join")
		}
		if strings.HasPrefix(err.Error(), "The hub did not answer") || ctx.Err() != nil {
			return err
		}
		return errors.New("could not join, request a fresh sq invite and run sq join again")
	}
	var joined pool.Joined
	if res.Joined != nil {
		joined = *res.Joined
	} else if res.Pending != nil {
		showPendingCode(out, res.Pending.Code)
		joined, err = waitForApproval(ctx, paths, out)
		if err != nil {
			return err
		}
	}
	if refresh {
		fmt.Fprintln(out, "Updated the hub address.")
	} else if !c.script {
		fmt.Fprintf(out, "Joined as %s.\n", text.Line(joined.WorkerName))
	}
	if c.script {
		if !refresh {
			fmt.Fprintf(out, "Joined hub %s as %s.\n", text.Line(joined.HubAddress), text.Line(joined.WorkerName))
		} else {
			fmt.Fprintln(out, "Hub", text.Line(joined.HubAddress))
		}
		fmt.Fprintf(out, "Hub key fingerprint: %s\n", text.Line(joined.HubFingerprint))
		fmt.Fprintln(out, "Jobs from this hub will run on your local model.")
	}
	return nil
}

func ignoreNotRunning(err error) error {
	if errors.Is(err, transport.ErrNotRunning) {
		return nil
	}
	return err
}

func loadOptionalConfig(path string) (*config.Config, error) {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return config.Load(path)
}

func redeem(ctx context.Context, p config.Paths, token, name string, allowPublic bool) (pool.JoinResult, error) {
	if err := worker.EnsureControl(ctx, p); err != nil {
		return pool.JoinResult{}, err
	}
	var res pool.JoinResult
	err := worker.Post(ctx, p, "/join", map[string]any{"invite": token, "name": name, "public": allowPublic}, &res)
	return res, err
}
