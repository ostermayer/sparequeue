package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/kind"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/transport"
)

func (c *command) machinesArgs(args []string) error {
	if len(args) == 0 {
		return nil
	}
	if len(args) == 2 && args[0] == "first" && config.ValidName(args[1]) {
		c.sub = "first"
		c.name = args[1]
		return nil
	}
	return errors.New("use sq machines or sq machines first NAME")
}

func (c command) runMachines(ctx context.Context, p config.Paths, cfg *config.Config, out io.Writer) error {
	if cfg == nil || cfg.Hub == nil {
		return errors.New("make this computer the hub with sq invite")
	}
	known, err := hubMachineNames(ctx, p, cfg)
	if err != nil {
		return err
	}
	if c.sub == "first" {
		order, err := hub.MoveMachineFirst(p.State, known, c.name)
		if err != nil {
			return err
		}
		if err := hub.AskReloadOrder(ctx, p); err != nil && !errors.Is(err, transport.ErrNotRunning) {
			return err
		}
		for i, name := range order {
			fmt.Fprintf(out, "%d  %s\n", i+1, text.Line(name))
		}
		return nil
	}
	saved, err := hub.LoadMachineOrder(p.State)
	if err != nil {
		return err
	}
	order := hub.OrderNames(known, saved)
	if len(order) == 0 {
		fmt.Fprintln(out, "No machines yet. Add one with sq invite.")
		return nil
	}
	for i, name := range order {
		fmt.Fprintf(out, "%d  %s\n", i+1, text.Line(name))
	}
	return nil
}

func hubMachineNames(ctx context.Context, p config.Paths, cfg *config.Config) ([]string, error) {
	if ms, err := hub.AskStatus(ctx, p); err == nil {
		names := make([]string, len(ms))
		for i, m := range ms {
			names[i] = m.Name
		}
		return names, nil
	} else if !transport.Unavailable(err) {
		return nil, err
	}
	var names []string
	seen := map[string]bool{}
	for _, w := range cfg.Hub.Workers {
		if !seen[w.Name] {
			seen[w.Name] = true
			names = append(names, w.Name)
		}
	}
	if ps, err := pool.Open(p.State); err == nil {
		if enrolled, err := ps.Workers(); err == nil {
			for _, w := range enrolled {
				if !seen[w.Name] {
					seen[w.Name] = true
					names = append(names, w.Name)
				}
			}
		}
	}
	return names, nil
}

func checkTargetMachine(ctx context.Context, p config.Paths, cfg *config.Config, target, wantedModel string, out io.Writer) error {
	known, err := hubMachineNames(ctx, p, cfg)
	if err != nil {
		return err
	}
	if !slices.Contains(known, target) {
		return fmt.Errorf("unknown machine %q; see sq machines", target)
	}
	if ms, err := hub.AskStatus(ctx, p); err == nil {
		for _, m := range ms {
			if m.Name != target {
				continue
			}
			switch m.State {
			case llm.Gone, llm.Inactive, llm.Paused, llm.Problem:
				fmt.Fprintf(out, "Note: machine %s is %s; the job will wait for it.\n", text.Line(target), text.Line(string(m.State)))
			default:
				if wantedModel != "" && m.Model != "" && m.Model != wantedModel {
					fmt.Fprintf(out, "Note: machine %s runs %s (job wants %s); the job will wait for it.\n", text.Line(target), text.Line(m.Model), text.Line(wantedModel))
				}
			}
			break
		}
	}
	return nil
}

func (c command) addJob(ctx context.Context, paths config.Paths, cfg *config.Config, store *queue.Store, folder string, out io.Writer) error {
	k, err := kind.Load(folder, c.kind)
	if err != nil {
		return err
	}
	if k.NeedsCode && c.repo == "" {
		return fmt.Errorf("kind %q needs a repository and revision", k.Name)
	}
	if c.workerName != "" {
		if err := checkTargetMachine(ctx, paths, cfg, c.workerName, c.model, out); err != nil {
			return err
		}
	}
	brief := []byte(c.message)
	if c.brief != "" {
		brief, err = readBrief(c.brief)
		if err != nil {
			return errors.New("check the brief file and run sq help " + c.action)
		}
	}
	return store.Add(ctx, queue.New{Name: c.name, Kind: k, Model: c.model, Worker: c.workerName, Repo: c.repo, Revision: c.revision, Brief: brief})
}
