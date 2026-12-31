package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/setup"
	"github.com/ostermayer/sparequeue/internal/worker"
)

func (c *command) setupArgs(args []string) error {
	for _, arg := range args {
		if arg == "--yes" {
			c.yes = true
			continue
		}
		return errors.New("use sq setup [--yes]")
	}
	return nil
}

func (c *command) modelsArgs(args []string) error {
	if len(args) == 0 {
		return nil
	}
	if args[0] != "remove" {
		return errors.New("use sq models [remove NAME [--yes]]")
	}
	c.sub = "remove"
	var vals []string
	for _, arg := range args[1:] {
		if arg == "--yes" {
			c.yes = true
			continue
		}
		vals = append(vals, arg)
	}
	if len(vals) != 1 || vals[0] == "" || strings.HasPrefix(vals[0], "-") {
		return errors.New("use sq models remove NAME [--yes]")
	}
	c.name = vals[0]
	return nil
}

func (c *command) modelArgs(args []string) error {
	var vals []string
	for _, arg := range args {
		if arg == "--yes" {
			c.yes = true
			continue
		}
		vals = append(vals, arg)
	}
	if len(vals) != 1 || vals[0] == "" || strings.HasPrefix(vals[0], "-") {
		return errors.New("use sq model NAME|ORG/NAME[:QUANT]|github:OWNER/REPO [--yes]")
	}
	c.model = vals[0]
	return nil
}

func (c command) runSetup(ctx context.Context, p config.Paths, cfg *config.Config, out io.Writer) error {
	return c.runSetupFlow(ctx, p, cfg, out, false)
}

func (c command) runSetupFlow(ctx context.Context, p config.Paths, cfg *config.Config, out io.Writer, inJoin bool) error {
	plan := setup.Inspect(cfg, p.State)
	if plan.Ready() {
		if !inJoin {
			fmt.Fprintln(out, "Everything is ready.")
			printOptionalPackages(out, plan.Optional)
		}
		return nil
	}
	if summary := plan.Summary(); summary != "" {
		fmt.Fprintln(out, summary)
	}
	remaining := false
	if plan.LlamaManual != "" {
		fmt.Fprintln(out, plan.LlamaManual)
		remaining = true
	}

	if plan.NeedsLlama {
		mb := max(int((plan.LlamaBuild.Size+(1<<20)-1)/(1<<20)), 1)
		install := c.yes
		if !install {
			if !interactive(out) {
				fmt.Fprintf(out, "Run sq setup --yes to install llama.cpp (%d MB).\n", mb)
				remaining = true
			} else {
				ok, err := dialog(os.Stdin, out).confirm(ctx, fmt.Sprintf("Install llama.cpp (%d MB) now?", mb), true)
				if err != nil {
					return err
				}
				install = ok
				if !install {
					remaining = true
				}
			}
		}
		if install {
			if err := worker.EnsureControl(ctx, p); err != nil {
				return err
			}
			if err := worker.Post(ctx, p, "/setup", setup.Request{Server: true}, nil); err != nil {
				return err
			}
			prog, err := waitSetup(ctx, p, out)
			if err != nil {
				return err
			}
			if prog != nil && prog.Error != "" {
				return errors.New(prog.Error)
			}
			fmt.Fprintf(out, "Installed llama.cpp %s.\n", setup.Version)
			for _, extra := range setup.MissingRuntimePackages(plan.Dist, setup.Installed(p.State)) {
				dup := false
				for _, existing := range plan.Packages {
					if existing.Package == extra.Package {
						dup = true
						break
					}
				}
				if !dup {
					plan.Packages = append(plan.Packages, extra)
				}
			}
		}
	}

	for _, pkg := range plan.Packages {
		if len(pkg.Command) == 0 {
			if strings.Contains(pkg.Package, ".so") {
				fmt.Fprintf(out, "Install the system library %s with your distribution's package manager.\n", pkg.Package)
			} else {
				fmt.Fprintf(out, "Install package %s with your distribution's package manager.\n", pkg.Package)
			}
			remaining = true
			continue
		}
		cmdStr := strings.Join(pkg.Command, " ")
		// Never run sudo under --yes, without a terminal, or on NixOS.
		if c.yes || !interactive(out) || plan.Dist == "nixos" {
			fmt.Fprintf(out, "Run this command to install %s:\n  %s\n", pkg.Label, cmdStr)
			remaining = true
			continue
		}
		fmt.Fprintf(out, "Command for %s: %s\n", pkg.Label, cmdStr)
		ok, err := dialog(os.Stdin, out).confirm(ctx, "Run "+cmdStr+"?", false)
		if err != nil {
			return err
		}
		if !ok {
			remaining = true
			continue
		}
		cmd := exec.CommandContext(ctx, pkg.Command[0], pkg.Command[1:]...)
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s failed: %w", cmdStr, err)
		}
	}

	printOptionalPackages(out, plan.Optional)
	if remaining {
		return errors.New("complete the remaining system step above, then run sq setup again")
	}
	if !inJoin {
		fmt.Fprintln(out, "Everything is ready.")
	}
	return nil
}

func printOptionalPackages(out io.Writer, pkgs []setup.SystemPackage) {
	for _, pkg := range pkgs {
		if len(pkg.Command) > 0 {
			fmt.Fprintf(out, "Optional for tray clipboard (%s): %s\n", pkg.Label, strings.Join(pkg.Command, " "))
		}
	}
}

func waitSetup(ctx context.Context, p config.Paths, out io.Writer) (*setup.Progress, error) {
	printer := newProgressPrinter(out)
	defer printer.finish()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		s, err := worker.AskStatus(ctx, p)
		if err != nil {
			if ctx.Err() != nil {
				printer.finish()
				fmt.Fprintln(out, "Setup continues in the background. Run sq status to check progress.")
				return nil, ctx.Err()
			}
			return nil, err
		}
		if s.Setup != nil {
			if s.Setup.Active {
				printer.update(*s.Setup)
			} else {
				return s.Setup, nil
			}
		}
		select {
		case <-ctx.Done():
			printer.finish()
			fmt.Fprintln(out, "Setup continues in the background. Run sq status to check progress.")
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}
