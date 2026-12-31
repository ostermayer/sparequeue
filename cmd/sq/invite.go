package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/worker"
)

func addressHint(p config.Paths, out io.Writer) error {
	store, err := pool.Open(p.State)
	if err != nil {
		return err
	}
	s, err := store.HubState()
	if err != nil {
		return err
	}
	var names []string
	for _, w := range s.Workers {
		if w.NeedsAddress {
			names = append(names, text.Line(w.Name))
		}
	}
	if s.Listen != "" && len(names) > 0 {
		label := "workers still need"
		if len(names) == 1 {
			label = "worker still needs"
		}
		fmt.Fprintf(out, "%d %s the new address: %s. Run sq invite here and sq join there.\n", len(names), label, strings.Join(names, ", "))
	}
	return nil
}

func chooseNetwork(ctx context.Context, store *pool.Store, out io.Writer) error {
	state, err := store.HubState()
	if err != nil || state.Listen != "" {
		return err
	}
	networks, err := pool.Networks()
	if err != nil {
		return err
	}
	networks = preferNetworkChoices(networks)
	choice := 0
	if interactive(out) && len(networks) > 1 {
		fmt.Fprintln(out, "Choose the network that the other computers also use.")
		var labels []string
		for _, n := range networks {
			kind := "Local network"
			if n.VPN {
				kind = "Tailscale or VPN"
			}
			ip, _, _ := net.SplitHostPort(n.Address)
			labels = append(labels, fmt.Sprintf("%s (%s) %s", kind, n.Interface, ip))
		}
		choice, err = dialog(os.Stdin, out).selectOne(ctx, "Network", labels, 0)
		if err != nil {
			return err
		}
	}
	return store.SetListen(networks[choice].Address, false)
}

func issue(ctx context.Context, paths config.Paths, store *pool.Store, cfg *config.Config, name string) (pool.Invitation, error) {
	var reserved []string
	if cfg != nil && cfg.Hub != nil {
		for _, m := range cfg.Hub.Workers {
			reserved = append(reserved, m.Name)
		}
	}
	return hub.IssueInvite(ctx, paths, store, reserved, name)
}

func handleUsedInviteAlert(name string, alertedUsed, alertedAnon *bool, prompt func(string) error) error {
	if name != "" {
		*alertedUsed = true
	} else if *alertedAnon {
		return nil
	} else {
		*alertedAnon = true
	}
	return prompt(name)
}

func (c command) invite(ctx context.Context, p config.Paths, out io.Writer) error {
	store, err := pool.Open(p.State)
	if err != nil {
		return err
	}
	if _, err := loadOptionalConfig(p.Config); err != nil {
		return err
	}
	if err := chooseNetwork(ctx, store, out); err != nil {
		return err
	}
	cfg, err := addRole(p, "hub")
	if err != nil {
		return err
	}
	if err = hub.Start(ctx, p); err != nil {
		return err
	}
	inv, err := issue(ctx, p, store, cfg, c.name)
	if err != nil {
		return err
	}
	if !interactive(out) {
		_, err = fmt.Fprintln(out, inv.Token)
		return err
	}
	state, err := store.HubState()
	if err != nil {
		return err
	}
	if state.Public {
		fmt.Fprintln(out, "Warning: anyone who reaches the public port can attempt a join.")
	}
	if links, err := hub.Networks(ctx, p); err == nil {
		for _, n := range links {
			if !n.Active {
				fmt.Fprintln(out, "Waiting for the network address", text.Line(n.Address))
			}
		}
	}
	fmt.Fprintln(out, "Everyone on this network can reach the port. A new worker needs the invite.")
	for _, a := range state.Addresses() {
		firewallHint(ctx, out, a)
	}
	fmt.Fprintln(out, "The worker sees the code of the jobs it takes.")
	fmt.Fprintln(out, inv.Token)
	fmt.Fprintln(out, "On the other computer, run sq join and paste this.")
	until := inv.Expires.Local().Format("15:04:05 MST")
	fmt.Fprintf(out, "Valid once until %s. Ctrl-C stops waiting.\n", until)
	var reserved []string
	if cfg != nil && cfg.Hub != nil {
		for _, m := range cfg.Hub.Workers {
			reserved = append(reserved, m.Name)
		}
	}
	q := dialog(os.Stdin, out)
	alertedUsed, alertedAnon := false, false
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	for {
		now := time.Now()
		workers, err := store.Workers()
		if err != nil {
			return err
		}
		for _, w := range workers {
			if w.InviteID == inv.ID {
				fmt.Fprintf(out, "%s joined.\n", text.Line(w.Name))
				return nil
			}
		}
		if !alertedUsed {
			if alerts, err := store.UsedAlerts(now); err == nil {
				for _, a := range alerts {
					if a.InviteID == inv.ID {
						if err := handleUsedInviteAlert(a.Name, &alertedUsed, &alertedAnon, func(string) error {
							return promptUsedInviteAlert(ctx, p, store, q, a, out)
						}); err != nil {
							return err
						}
					}
				}
			}
		}
		if pending, err := store.Pending(now); err == nil {
			for _, pw := range pending {
				if pw.ID == inv.ID {
					done, err := promptPendingApproval(ctx, p, store, reserved, q, pw, out)
					if done || err != nil {
						return err
					}
				}
			}
		}
		if !now.Before(inv.Expires) {
			return errors.New("the invite expired, run sq invite again")
		}
		select {
		case <-ctx.Done():
			fmt.Fprintln(out, "Stopped waiting. The invite stays valid until", until)
			return nil
		case <-tick.C:
		}
	}
}

func (c command) join(ctx context.Context, p config.Paths, out io.Writer) error {
	cfg, err := loadOptionalConfig(p.Config)
	if err != nil {
		return err
	}
	if c.script {
		return c.runJoin(ctx, p, cfg, os.Stdin, out)
	}
	if !interactive(out) {
		return errors.New("read an invite from standard input with sq join -")
	}
	q := dialog(os.Stdin, out)
	if c.repaste {
		fmt.Fprintln(out, "To keep the invite out of the process list, paste it here.")
	}
	store, err := pool.Open(p.State)
	if err != nil {
		return err
	}
	_, err = store.LoadJoined()
	refresh := err == nil
	if err != nil && !errors.Is(err, pool.ErrNotJoined) {
		return err
	}
	if refresh && !c.repaste && cfg != nil && cfg.Worker != nil {
		s := worker.Inactive(ctx, p, *cfg.Worker)
		if len(s.Missing) > 0 {
			resume, err := q.confirm(ctx, "Continue setting up this worker?", true)
			if err != nil {
				return err
			}
			if resume {
				return startWorker(ctx, p, *cfg.Worker, out, true)
			}
		}
	}
	if !refresh && !c.repaste {
		done, err := resumePendingJoin(ctx, p, store, q, out)
		if done || err != nil {
			return err
		}
	}
	token, err := q.hidden(ctx, "Paste the invite:")
	if err != nil {
		return err
	}
	inv, err := pool.ParseInvite(token)
	if err != nil {
		return errors.New("paste the complete invite into sq join")
	}
	fmt.Fprintf(out, "Hub %s  Key %.16s…\n", text.Line(strings.Join(append([]string{inv.Address}, inv.Alternates...), ", ")), inv.Fingerprint)
	fmt.Fprintln(out, "Jobs from this hub will run on this model.")
	if nonPriv, addrs := pool.InviteNeedsPublicConfirm(inv); nonPriv && !c.public {
		fmt.Fprintf(out, "Warning: this hub address is not on your private network: %s\n", text.Line(strings.Join(addrs, ", ")))
		fmt.Fprintln(out, "A public address or host name may point to a computer you do not control.")
		ok, err := q.confirm(ctx, "Connect to this public or named address?", false)
		if err != nil || !ok {
			return err
		}
		c.public = true
	}
	question := "Join?"
	if refresh {
		question = "Update the address of this hub?"
	}
	ok, err := q.confirm(ctx, question, false)
	if err != nil || !ok {
		return err
	}
	if err = c.runJoin(ctx, p, cfg, strings.NewReader(token), out); err != nil {
		return err
	}
	if refresh {
		return nil
	}
	cfg, err = localConfig(p)
	if err != nil {
		return err
	}
	return startWorker(ctx, p, *cfg.Worker, out, true)
}
