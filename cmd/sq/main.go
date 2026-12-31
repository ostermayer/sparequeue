// Command sq runs a queue or a worker and reads the local state.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/kind"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/sandbox"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/ui"
	"github.com/ostermayer/sparequeue/internal/watch"
	"github.com/ostermayer/sparequeue/internal/worker"
)

const version = "0.1.0-dev"

var failedJob = errors.New("the job failed")

func main() {
	if len(os.Args) > 1 && os.Args[1] == "probe" {
		os.Exit(sandbox.Probe(os.Args[2:]))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	code := run(ctx, os.Args[1:], &terminal{to: os.Stdout}, &terminal{to: os.Stderr})
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, out, problems io.Writer) int {
	c, err := parse(args)
	if err != nil {
		fmt.Fprintf(problems, "SpareQueue: %s\n", nextStep(c, err))
		return 2
	}
	if c.repaste && !interactive(out) {
		fmt.Fprintln(problems, "To keep the invite out of the process list, paste it into sq join instead.")
		return 2
	}
	c.errOut = problems
	err = c.guarded(ctx, out)
	switch {
	case err == nil:
		return 0
	case errors.Is(err, failedJob):
		return 3
	case errors.Is(err, io.EOF):
		fmt.Fprintln(problems, "Input ended. Run sq help for options.")
		return 1
	case errors.Is(err, transport.ErrNotRunning):
		fmt.Fprintln(problems, "Start this computer with sq start.")
		return 1
	case errors.Is(err, context.Canceled):
		return 130
	default:
		fmt.Fprintf(problems, "SpareQueue: %s\n", nextStep(c, err))
		return 1
	}
}

func (c command) execute(ctx context.Context, out io.Writer) error {
	switch c.action {
	case "home":
		if interactive(out) {
			return home(ctx, out)
		}
		fallthrough
	case "help":
		page, err := details(c.name)
		if err != nil {
			return err
		}
		_, err = io.WriteString(out, page)
		return err
	case "version":
		_, err := fmt.Fprintln(out, "SpareQueue", version)
		return err
	}
	if c.sub == "login" {
		return c.desktop(ctx, config.Paths{}, out)
	}
	paths, err := config.DefaultPaths()
	if err != nil {
		return err
	}
	if c.action == "desktop" {
		return c.desktop(ctx, paths, out)
	}
	if c.action == "kinds" {
		return listKinds(out, kind.Folder(paths))
	}
	switch c.action {
	case "start", "stop", "pause", "resume", "status":
		return c.computer(ctx, paths, out)
	case "join":
		return c.join(ctx, paths, out)
	case "invite":
		return c.invite(ctx, paths, out)
	case "workers":
		if c.sub == "remove" && !c.yes {
			if !interactive(out) {
				return fmt.Errorf("confirm with sq workers remove %s --yes", c.name)
			}
			ok, e := dialog(os.Stdin, out).confirm(ctx, "Disconnect "+c.name+" and return its jobs to the queue?", false)
			if e != nil || !ok {
				return e
			}
		}
		cfg, e := loadOptionalConfig(paths.Config)
		if e != nil {
			return e
		}
		return c.runPoolHub(ctx, paths, cfg, out)
	case "hub":
		if c.sub == "listen" {
			return c.runPoolHub(ctx, paths, nil, out)
		}
	}
	var cfg *config.Config
	switch c.action {
	case "list", "ui", "tray", "watch", "models", "model", "worker", "leave", "history", "setup":
		cfg, err = localConfig(paths)
	default:
		cfg, err = loadOptionalConfig(paths.Config)
		if err == nil && cfg == nil {
			return errors.New("make this computer the hub with sq invite")
		}
	}
	if err != nil {
		return err
	}
	if c.action == "setup" {
		return c.runSetup(ctx, paths, cfg, out)
	}
	if c.action == "models" {
		return c.runModels(ctx, paths, cfg.Worker, out)
	}
	if c.action == "model" {
		return c.runModelCommand(ctx, paths, cfg.Worker, out)
	}
	if c.action == "worker" || c.action == "leave" {
		return c.worker(ctx, paths, cfg.Worker, out)
	}
	if c.action == "history" {
		return c.runHistory(ctx, paths, cfg, out)
	}
	if c.action == "machines" {
		return c.runMachines(ctx, paths, cfg, out)
	}
	if c.action == "tray" {
		return runTray(ctx, paths, cfg)
	}
	source := &watch.Source{Config: cfg, Paths: paths}
	if cfg.Hub != nil {
		if c.action == "accept" {
			return accept(ctx, cfg, paths, c.name)
		}
		source.Store, err = queue.Open(paths.State)
		if err != nil {
			return err
		}
		e := cfg.Hub.Export
		source.Store.ExportLimits = queue.ExportLimits{MaxListingBytes: int64(e.MaxListingMiB) << 20, MaxFiles: e.MaxFiles, MaxFileBytes: int64(e.MaxFileMiB) << 20, MaxTotalBytes: int64(e.MaxTotalMiB) << 20}
	}
	switch c.action {
	case "ui":
		return ui.Run(ctx, ui.Local{Watch: source, Store: source.Store, Paths: paths})
	case "watch":
		return source.Write(ctx, raw(out))
	case "list":
		snapshot, err := source.Snapshot(ctx)
		if err != nil {
			return err
		}
		return list(out, snapshot, paths, cfg)
	}
	if cfg.Hub == nil {
		return errors.New("make this computer the hub with sq invite")
	}
	if c.action == "hub" {
		h := hub.Hub{Config: *cfg.Hub, Paths: paths, Store: source.Store, Out: out, Poll: hub.DefaultPoll, Rest: hub.DefaultRest}
		return h.Run(ctx)
	}
	return c.job(ctx, paths, cfg, source.Store, kind.Folder(paths), out)
}

func accept(ctx context.Context, cfg *config.Config, p config.Paths, name string) error {
	if !cfg.Hub.Has(name) || (cfg.Worker != nil && cfg.Worker.Hub == "" && cfg.Worker.Name == name) {
		return fmt.Errorf("%q is not a configured remote worker", name)
	}
	if err := files.PrivateFolder(p.Run); err != nil {
		return err
	}
	return transport.Accept(ctx, worker.HubSocket(p, name), os.Stdin, os.Stdout)
}

func (c command) job(ctx context.Context, paths config.Paths, cfg *config.Config, store *queue.Store, folder string, out io.Writer) error {
	switch c.action {
	case "add":
		return c.addJob(ctx, paths, cfg, store, folder, out)
	case "review", "ask":
		return c.send(ctx, paths, cfg, store, folder, out)
	case "retry":
		if c.workerName != "" {
			if err := checkTargetMachine(ctx, paths, cfg, c.workerName, c.model, out); err != nil {
				return err
			}
		}
		return store.RetryWith(c.name, queue.RetryOptions{Worker: c.workerName, Model: c.model})
	case "remove":
		return store.Remove(c.name)
	case "mark":
		if c.id == "" {
			return store.MarkText(c.name, c.verdict, c.note)
		}
		return store.Mark(c.name, c.id, c.verdict, c.note)
	case "wait":
		job, err := waitForJob(ctx, paths, store, c.name, c.errOut)
		if err != nil {
			return err
		}
		if err := show(out, job, false); err != nil {
			return err
		}
		if job.Phase == queue.Failed {
			return failedJob
		}
		return nil
	default:
		if c.name == "" {
			jobs, err := store.List()
			if err != nil {
				return err
			}
			if len(jobs) == 0 {
				return errors.New(`send a job with sq ask "TEXT"`)
			}
			c.name = jobs[len(jobs)-1].Name
		}
		job, err := store.Get(c.name)
		if err != nil {
			return err
		}
		if !c.json && job.Phase != queue.Waiting && !job.Seen {
			_ = store.MarkSeen(job.Name)
		}
		return show(out, job, c.json)
	}
}

func readBrief(path string) ([]byte, error) {
	file := os.Stdin
	if path != "-" {
		var err error
		file, err = os.Open(path)
		if err != nil {
			return nil, err
		}
		defer file.Close()
	}
	return io.ReadAll(io.LimitReader(file, queue.MaxBrief+1))
}

// A pool worker may have joined before it has saved any configuration.
func localConfig(p config.Paths) (*config.Config, error) {
	cfg, err := loadOptionalConfig(p.Config)
	if err != nil || cfg != nil {
		return cfg, err
	}
	w := worker.DefaultConfig(p)
	return &config.Config{Worker: &w}, nil
}
