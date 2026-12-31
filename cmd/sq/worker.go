package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/worker"
)

func (c command) worker(ctx context.Context, p config.Paths, cfg *config.Worker, out io.Writer) error {
	if c.name == "stop" {
		return worker.AskStop(ctx, p)
	}
	if cfg == nil {
		return errors.New("this command needs a worker configuration")
	}
	if c.action == "models" {
		for _, m := range worker.ModelsFor(*cfg, p.State) {
			fits := "does not fit"
			if m.Fits {
				fits = "fits"
			}
			fmt.Fprintf(out, "%s  %d bytes  %s  selected=%t\n", m.Name, m.SizeBytes, fits, m.Selected)
		}
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	w := worker.Worker{Config: *cfg, Paths: p, Home: home, Out: out}
	switch c.name {
	case "control", "run":
		return w.Serve(ctx, c.name == "run")
	case "test":
		return w.Test(ctx)
	case "status", "power":
		if len(c.values) == 0 {
			return printStatus(ctx, p, *cfg, out, c.name == "power")
		}
	}
	if c.name == "start" || c.name == "available" || c.name == "power" || c.action == "model" || c.action == "leave" {
		if err := worker.EnsureControl(ctx, p); err != nil {
			return err
		}
	}
	if c.action == "leave" {
		return worker.Post(ctx, p, "/leave", nil, nil)
	}
	if c.action == "model" {
		if err := worker.Post(ctx, p, "/model", map[string]string{"name": c.model}, nil); err != nil {
			return err
		}
		return printStatus(ctx, p, *cfg, out, false)
	}
	switch c.name {
	case "power":
		next, err := settings(c.values)
		if err != nil {
			return err
		}
		if err := worker.Post(ctx, p, "/power", next, nil); err != nil {
			return err
		}
		return printStatus(ctx, p, *cfg, out, true)
	case "answer":
		return worker.Post(ctx, p, "/power/answer", worker.Answer{ID: c.values[0], Choice: c.values[1]}, nil)
	case "start", "available":
		terminal := c.action != "desktop" && interactive(out)
		if err := worker.Post(ctx, p, "/available", map[string]bool{"available": true, "terminal": terminal}, nil); err != nil {
			return err
		}
		s, err := worker.AskStatus(ctx, p)
		if err != nil {
			return err
		}
		if q := s.Power.Question; q != nil && terminal {
			if err := ask(ctx, p, q, out); err != nil {
				return err
			}
		}
		if c.action == "start" {
			return nil
		}
	case "pause", "resume", "inactive":
		if err := worker.Post(ctx, p, "/"+c.name, nil, nil); err != nil {
			return err
		}
	}
	return printStatus(ctx, p, *cfg, out, false)
}

// Send only the requested changes. The worker merges them with the latest
// settings and checks the result while it owns the change.
func settings(args []string) (map[string]any, error) {
	patch := make(map[string]any)
	for _, arg := range args {
		key, value, found := strings.Cut(arg, "=")
		if !found {
			return nil, errors.New("use SETTING=VALUE")
		}
		switch key {
		case "on_power", "on_battery", "start_on_battery":
			patch[key] = value
		case "min_battery", "ask_seconds":
			n, err := strconv.Atoi(value)
			if err != nil {
				return nil, err
			}
			patch[key] = n
		default:
			return nil, fmt.Errorf("unknown setting %q", key)
		}
	}
	return patch, nil
}

func printStatus(ctx context.Context, p config.Paths, cfg config.Worker, out io.Writer, power bool) error {
	s, err := worker.AskStatus(ctx, p)
	if errors.Is(err, transport.ErrNotRunning) {
		s = worker.Inactive(ctx, p, cfg)
	} else if err != nil {
		return err
	}
	fmt.Fprintf(out, "%s  %s  %s  %s  offered=%t  loaded=%t\n", text.Line(s.Name), text.Line(s.Model), text.Line(s.Phase), text.Line(s.Detail), s.Hub, s.Loaded)
	if s.Joined != nil {
		fmt.Fprintf(out, "Jobs from hub %s will run on the selected model.\n", text.Line(s.Joined.HubAddress))
	}
	if s.Phase == "paused" && s.Power.OnBattery && !s.Manual {
		fmt.Fprintln(out, "Waiting for power")
	}
	if s.Power.Question != nil {
		fmt.Fprintf(out, "Question %s  %s  until %s\n", s.Power.Question.ID, s.Power.Question.Prompt, s.Power.Question.Deadline.Format(time.RFC3339))
	}
	if power {
		v := s.Power.Settings
		fmt.Fprintf(out, "has_battery=%t battery=%t percent=%d\non_battery=%s on_power=%s start_on_battery=%s min_battery=%d ask_seconds=%d\n", s.Power.HasBattery, s.Power.OnBattery, s.Power.Percent, v.OnBattery, v.OnPower, v.StartOnBattery, v.MinBattery, v.AskSeconds)
	}
	return nil
}

func ask(ctx context.Context, p config.Paths, q *worker.Question, out io.Writer) error {
	timed, cancel := context.WithDeadline(ctx, q.Deadline)
	defer cancel()
	answer, err := dialog(os.Stdin, out).line(timed, q.Prompt+" [y/N]")
	if errors.Is(err, context.DeadlineExceeded) {
		return nil
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	choice := "pause"
	switch strings.ToLower(answer) {
	case "y", "yes":
		choice = "continue"
	case "always-continue", "always-pause":
		choice = strings.ToLower(answer)
	}
	return worker.Post(ctx, p, "/power/answer", worker.Answer{ID: q.ID, Choice: choice}, nil)
}
