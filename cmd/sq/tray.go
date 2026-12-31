package main

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/history"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/setup"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/tray"
	"github.com/ostermayer/sparequeue/internal/worker"
)

type iconController struct {
	paths                    config.Paths
	cfg                      *config.Config
	exe, notice, pollStopped string
	pending                  tray.Item
	confirm, key             string
	fingerprint              string
	publicWarn               string
	joinPublic               bool
	firstOffer               bool
	expires                  time.Time
	appCtx                   context.Context
	pollStart, lastPoll      time.Time
	pollFailures             int
	dialogCancel             context.CancelFunc
	dialogCh                 <-chan joinDialogResult
	clearConfirmed           []history.Reference
	clip                     clipboard
	status                   worker.Status
}

func runTray(ctx context.Context, p config.Paths, cfg *config.Config) error {
	if runtime.GOOS != "linux" {
		return errors.New("the tray needs a Linux desktop")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	c := iconController{paths: p, cfg: cfg, exe: exe, appCtx: ctx}
	return tray.Run(ctx, tray.Source{Read: c.view, Do: c.click, Missing: func(ctx context.Context) {
		worker.Notify(ctx, "No tray host. On GNOME enable AppIndicator and KStatusNotifierItem Support. Use the launcher actions for now.")
	}})
}

func (c *iconController) roles() []string {
	var roles []string
	if c.cfg.Hub != nil {
		roles = append(roles, "hub")
	}
	if c.cfg.Worker != nil {
		roles = append(roles, "worker")
	}
	return roles
}

func loginEnabled(role string) bool {
	base, err := loginConfigDir()
	if err != nil {
		return false
	}
	name := "sparequeue-" + role
	unit := filepath.Join(base, "systemd/user", name+".service")
	link := filepath.Join(filepath.Dir(unit), "default.target.wants", filepath.Base(unit))
	if dst, err := os.Readlink(link); err == nil && dst == unit {
		yes, _ := checkManaged(unit)
		return yes
	}
	yes, _ := checkManaged(filepath.Join(base, "autostart", name+".desktop"))
	return yes
}

func (c *iconController) view(ctx context.Context, visible bool) tray.View {
	c.consumeJoinDialog()
	if c.key != "" && time.Now().After(c.expires) {
		c.reset()
	}
	v := tray.View{Hub: c.cfg.Hub != nil, Login: true, Notice: c.notice, Confirm: c.confirm, ConfirmKey: c.key}
	for _, role := range c.roles() {
		v.Login = v.Login && loginEnabled(role)
	}
	v.Fingerprint = c.fingerprint
	v.PublicWarning = c.publicWarn
	if v.Hub {
		if store, err := pool.Open(c.paths.State); err == nil {
			workers, err := store.Workers()
			if err != nil {
				v.Notice = "Cannot read pool membership"
			}
			for _, w := range workers {
				v.Workers = append(v.Workers, w.Name)
			}
			if pending, err := store.Pending(time.Now()); err == nil {
				for _, p := range pending {
					v.Pending = append(v.Pending, tray.PendingItem{Name: p.Name, Address: p.Address})
				}
			}
		}
		v.HubProblem, v.HubSummary = c.hubAttention(ctx)
		if visible {
			v.Overview = c.hubOverviewLines(ctx)
		}
	}
	if visible {
		v.History = c.historyView()
	}
	if w := c.cfg.Worker; w != nil {
		read := worker.AskStatus
		if visible {
			read = worker.Observe
		}
		s, err := read(ctx, c.paths)
		if errors.Is(err, transport.ErrNotRunning) {
			if cfg, err := config.Load(c.paths.Config); err == nil && cfg.Worker != nil {
				w = cfg.Worker
			}
			s = worker.Inactive(ctx, c.paths, *w)
		} else if err != nil {
			s.Phase = "problem"
			s.Detail = "Check the local worker"
		}
		c.pollPending(ctx, &s)
		c.status = s
		v.Local = &s
		if c.notice != "" {
			v.Notice = c.notice
		}
		v.NeedsJoin = w.PoolOnly
		if s.Phase != "inactive" {
			c.firstOffer = false
		}
		v.FirstOffer = c.firstOffer
		if visible {
			inspectCfg := c.cfg
			if c.paths.Config != "" {
				if loaded, lerr := config.Load(c.paths.Config); lerr == nil {
					inspectCfg = loaded
					c.cfg = loaded
				}
			}
			plan := setup.Inspect(inspectCfg, c.paths.State)
			if plan.NeedsLlama {
				v.InstallLlamaMB = max(int((plan.LlamaBuild.Size+(1<<20)-1)/(1<<20)), 1)
			}
			if len(plan.Packages) > 0 && len(plan.Packages[0].Command) > 0 {
				v.SetupCommand = strings.Join(plan.Packages[0].Command, " ")
			}
		}
	}
	return v
}

func (c *iconController) reset() {
	if c.dialogCancel != nil {
		c.dialogCancel()
		c.dialogCancel = nil
		c.dialogCh = nil
	}
	c.pending = tray.Item{}
	c.confirm, c.key, c.fingerprint, c.publicWarn = "", "", "", ""
	c.joinPublic = false
	c.clearConfirmed = nil
	c.clip = clipboard{}
}

func (c *iconController) ask(i tray.Item, question string) {
	c.pending = i
	c.key = rand.Text()
	c.confirm = question
	c.expires = time.Now().Add(2 * time.Minute)
}

func (c *iconController) click(ctx context.Context, i tray.Item) bool {
	c.consumeJoinDialog()
	c.notice = ""
	if i.Action == "quit" {
		if c.cfg.Worker != nil {
			if err := worker.AskStop(ctx, c.paths); err != nil && !errors.Is(err, transport.ErrNotRunning) {
				c.notice = "Could not stop the worker. Check Details."
				return false
			}
		}
		return true
	}
	if err := c.perform(ctx, i); err != nil {
		if c.notice == "" {
			c.notice = "Action failed. Open Details to check the worker."
		}
		if c.notice == noClipboard {
			worker.Notify(ctx, noClipboard)
		} else {
			worker.Notify(ctx, "SpareQueue action failed. Check the menu.")
		}
	}
	return false
}

func (c *iconController) perform(ctx context.Context, i tray.Item) error {
	switch i.Action {
	case "open":
		go func() {
			if openTerminal(ctx, c.exe) != nil {
				worker.Notify(ctx, "Install xdg-terminal-exec to open Details.")
			}
		}()
		return nil
	case "login":
		for _, role := range c.roles() {
			if err := login(role, i.Value == "true", c.exe, io.Discard); err != nil {
				return err
			}
		}
		return nil
	case "setup":
		// Never use the item's label or value as an opener argument.
		if path, err := exec.LookPath("xdg-open"); err == nil {
			go exec.CommandContext(ctx, path, tray.SetupGuide).Run()
		}
		return nil
	case "join":
		return c.prepareJoin(ctx)
	case "invite":
		return c.runInvite(ctx)
	case "remove":
		c.ask(i, "Remove "+i.Value+" from the pool?")
		return nil
	case "refuse":
		c.ask(i, "Refuse pending worker "+i.Value+"?")
		return nil
	case "cancel":
		c.reset()
		return nil
	case "confirm":
		if i.Value == "" || i.Value != c.key || !time.Now().Before(c.expires) {
			return errors.New("confirmation expired")
		}
		defer c.reset()
		if handled, err := c.confirmHistoryAction(c.pending); handled {
			return err
		}
		if c.pending.Action == "remove" {
			return (command{sub: "remove", name: c.pending.Value}).runPoolHub(ctx, c.paths, c.cfg, io.Discard)
		}
		if c.pending.Action == "refuse" {
			return (command{sub: "refuse", name: c.pending.Value}).runPoolHub(ctx, c.paths, c.cfg, io.Discard)
		}
		return c.join(ctx)
	}
	if handled, err := c.handleHistoryAction(i); handled {
		return err
	}
	if err := worker.EnsureControl(ctx, c.paths); err != nil {
		return err
	}
	post := func(path string, v any) error { return worker.Post(ctx, c.paths, "/"+path, v, nil) }
	switch i.Action {
	case "available":
		if _, err := worker.Observe(ctx, c.paths); err != nil {
			return err
		}
		return post(i.Action, map[string]bool{"available": i.Value == "true"})
	case "model":
		if err := post("model", map[string]string{"name": i.Value}); err != nil {
			return err
		}
		c.firstOffer = c.firstOffer || c.status.Model == ""
		return nil
	case "pause", "resume", "leave":
		return post(i.Action, nil)
	case "setup_server":
		return post("setup", setup.Request{Server: true})
	case "setup_cancel":
		return post("setup/cancel", nil)
	case "power":
		s, err := settings([]string{i.Value})
		if err != nil {
			return err
		}
		return post("power", s)
	case "answer":
		id, choice, _ := strings.Cut(i.Value, " ")
		return post("power/answer", worker.Answer{ID: id, Choice: choice})
	}
	return errors.New("unknown menu action")
}
