package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/setup"
	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/watch"
	"github.com/ostermayer/sparequeue/internal/worker"
)

// Serialize role additions with model and power changes in the worker.
func addRole(p config.Paths, role string) (*config.Config, error) {
	if err := files.PrivateFolder(filepath.Dir(p.Config)); err != nil {
		return nil, err
	}
	lock, err := files.Lock(p.Config + ".lock")
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	cfg, err := loadOptionalConfig(p.Config)
	if err != nil {
		return nil, err
	}
	if cfg == nil {
		cfg = &config.Config{}
	}
	if role == "hub" {
		if cfg.Hub != nil {
			return cfg, nil
		}
		cfg.Hub = &config.Hub{}
	} else {
		if cfg.Worker != nil {
			return cfg, nil
		}
		w := worker.DefaultConfig(p)
		cfg.Worker = &w
	}
	if err = files.WriteJSON(p.Config, cfg); err != nil {
		return nil, err
	}
	return config.Load(p.Config)
}

func (c command) computer(ctx context.Context, p config.Paths, out io.Writer) error {
	if c.action == "stop" {
		err := errors.Join(ignoreNotRunning(hub.Stop(ctx, p)), ignoreNotRunning(worker.AskStop(ctx, p)))
		if err == nil {
			fmt.Fprintln(out, "Stopped. Run sq start to restart.")
		}
		return err
	}
	cfg, err := localConfig(p)
	if err != nil {
		return err
	}
	if c.action == "status" {
		return computerStatus(ctx, p, cfg, out)
	}
	if cfg.Hub != nil {
		if c.action == "start" {
			err = hub.Start(ctx, p)
		} else {
			err = hub.Pause(ctx, p, c.action == "pause")
		}
		if err != nil {
			return err
		}
		if cfg.Worker == nil || c.action == "start" && cfg.Worker.PoolOnly && worker.Inactive(ctx, p, *cfg.Worker).Joined == nil {
			return computerStatus(ctx, p, cfg, out)
		}
	}
	if c.action == "start" {
		return startWorker(ctx, p, *cfg.Worker, out, false)
	}
	if err := worker.Post(ctx, p, "/"+c.action, nil, nil); err != nil {
		if transport.Unavailable(err) || errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) || strings.Contains(err.Error(), "start the worker first") {
			if cfg.Hub != nil {
				return computerStatus(ctx, p, cfg, out)
			}
			return errors.New("start this computer with sq start")
		}
		return err
	}
	return computerStatus(ctx, p, cfg, out)
}

func computerStatus(ctx context.Context, p config.Paths, cfg *config.Config, out io.Writer) error {
	next := "sq list"
	if cfg.Hub != nil {
		if store, serr := queue.Open(p.State); serr == nil {
			if jobs, jerr := store.List(); jerr == nil {
				var machines []watch.Machine
				if ms, merr := hub.AskStatus(ctx, p); merr == nil {
					for _, m := range ms {
						machines = append(machines, watch.Machine{Name: m.Name, Model: m.Model, State: m.State, Detail: m.Detail, Reason: m.Reason, Context: m.Context})
					}
				}
				if att := watch.ComputeAttention(jobs, machines, p.State, time.Now()); att != nil && att.Problem {
					fmt.Fprintf(out, "Problem: %s\n", text.Line(att.Summary))
					if att.NextStep != "" {
						next = att.NextStep
					}
				}
			}
		}
		paused, err := hub.Paused(ctx, p)
		switch {
		case transport.Unavailable(err):
			fmt.Fprintln(out, "Hub stopped.")
			next = "sq start"
		case err != nil:
			return err
		case paused:
			fmt.Fprintln(out, "Hub paused.")
			next = "sq resume"
		default:
			fmt.Fprintln(out, "Hub running.")
		}
		if err == nil {
			links, err := hub.Networks(ctx, p)
			if err != nil {
				return err
			}
			for _, l := range links {
				if l.Active {
					continue
				}
				host, _, _ := net.SplitHostPort(l.Address)
				if l.Blocked {
					fmt.Fprintf(out, "Cannot listen on %s. Choose a free port with sq hub listen ADDRESS:PORT.\n", text.Line(l.Address))
				} else {
					fmt.Fprintln(out, "Waiting for the network address", text.Line(host))
				}
			}
		}
		if err := addressHint(p, out); err != nil {
			return err
		}
	}
	if w := cfg.Worker; w != nil {
		s, err := worker.AskStatus(ctx, p)
		if transport.Unavailable(err) {
			s = worker.Inactive(ctx, p, *w)
		} else if err != nil {
			return err
		}
		if s.Joined == nil && w.PoolOnly {
			if s.Setup != nil && s.Setup.Active {
				fmt.Fprintln(out, "Setup:", text.Line(setup.FormatProgress(*s.Setup)))
			} else if s.Setup != nil && s.Setup.Error != "" {
				fmt.Fprintln(out, "Setup error:", text.Line(s.Setup.Error))
			}
			if cfg.Hub == nil {
				fmt.Fprintln(out, "Run sq invite here to make a hub or sq join to use this computer as a worker.")
				return nil
			}
			next = "sq join"
		} else {
			fmt.Fprintln(out, strings.TrimSpace("Worker "+text.Line(s.Name)+" "+text.Line(s.Phase)+" "+text.Line(s.Model)+" "+text.Line(s.Detail)))
			if s.Setup != nil && s.Setup.Active {
				fmt.Fprintln(out, "Setup:", text.Line(setup.FormatProgress(*s.Setup)))
			} else if s.Setup != nil && s.Setup.Error != "" {
				fmt.Fprintln(out, "Setup error:", text.Line(s.Setup.Error))
			}
			switch {
			case s.Manual:
				next = "sq resume"
			case s.Phase == "inactive" && len(s.Missing) > 0:
				fmt.Fprintln(out, text.Line(s.Missing[0]))
				if next != "sq resume" {
					next = "sq setup"
				}
			case s.Phase == "inactive":
				if next != "sq resume" {
					next = "sq start"
				}
			case s.Phase == "problem":
				if !s.Hub && s.Joined == nil {
					next = "sq start"
				} else if !s.Hub {
					next = "sq status"
				} else {
					next = "sq stop, then sq worker test"
				}
			case cfg.Hub == nil:
				next = "sq stop"
			}
		}
	}
	fmt.Fprintln(out, "Next:", next)
	return nil
}

func startWorker(ctx context.Context, p config.Paths, w config.Worker, out io.Writer, joining bool) error {
	if joining && interactive(out) {
		plan := setup.Inspect(&config.Config{Worker: &w}, p.State)
		if !plan.Ready() {
			if err := (command{action: "setup"}).runSetupFlow(ctx, p, &config.Config{Worker: &w}, out, true); err != nil {
				return err
			}
			if reloaded, err := localConfig(p); err == nil && reloaded.Worker != nil {
				w = *reloaded.Worker
			}
		}
	}
	s := worker.Inactive(ctx, p, w)
	if w.PoolOnly && s.Joined == nil {
		return errors.New("run sq join to connect this worker to a hub")
	}
	if len(s.Missing) > 0 {
		if !strings.HasPrefix(s.Missing[0], "Select a model") && !strings.HasPrefix(s.Missing[0], "Install a model") && !strings.HasPrefix(s.Missing[0], "The selected model disappeared") {
			return fmt.Errorf("%s Then run sq start", text.Line(s.Missing[0]))
		}
		if strings.HasPrefix(s.Missing[0], "The selected model disappeared") {
			fmt.Fprintln(out, text.Line(s.Missing[0]))
		}
		if err := chooseLocal(ctx, p, s.Models, out, joining); err != nil {
			return err
		}
		if reloaded, err := localConfig(p); err == nil && reloaded.Worker != nil {
			w = *reloaded.Worker
		}
	}
	if joining {
		ok, err := dialog(os.Stdin, out).confirm(ctx, "Start now?", true)
		if err != nil {
			return err
		}
		if !ok {
			fmt.Fprintln(out, "Worker inactive. Run sq start when ready.")
			return nil
		}
	}
	if err := (command{action: "start", name: "start"}).worker(ctx, p, &w, out); err != nil {
		return err
	}
	if w.PoolOnly && !waitForHubLink(ctx, p, 3*time.Second) {
		fmt.Fprintln(out, "Connecting to the hub... Run sq status to check.")
		return nil
	}
	fmt.Fprintln(out, "This worker takes jobs when available. Run sq stop to stop.")
	return nil
}

func waitForHubLink(ctx context.Context, p config.Paths, limit time.Duration) bool {
	deadline := time.Now().Add(limit)
	for {
		if st, err := worker.AskStatus(ctx, p); err == nil {
			if st.Hub {
				return true
			}
			if st.Phase == "problem" || st.Phase == "inactive" {
				return false
			}
		}
		if !time.Now().Before(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
}
