package worker

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/setup"
	"github.com/ostermayer/sparequeue/internal/transport"
)

type control struct {
	lastAction                                                 time.Time
	joining                                                    chan struct{}
	changing                                                   chan struct{}
	models                                                     modelCache
	cancelSetup                                                context.CancelFunc
	setupDone                                                  chan struct{}
	setupModel                                                 string
	setup                                                      *setup.Progress
	lastRead                                                   time.Time
	lastSupply                                                 Supply
	dismiss                                                    context.CancelFunc
	mu                                                         sync.Mutex
	worker                                                     Worker
	ctx                                                        context.Context
	stop                                                       context.CancelFunc
	started                                                    time.Time
	joined                                                     *pool.Joined
	power                                                      policy
	observer                                                   time.Time
	notify                                                     bool
	lastQuestion, lastPhase, terminalQuestion, checkedQuestion string
	proxy                                                      *proxy
	disconnect                                                 context.CancelFunc
	linkDone                                                   chan struct{}
}

func (w *Worker) Start(ctx context.Context) error { return w.Serve(ctx, true) }

// Serve binds before any large scan. The lock outlives both listeners and the model.
func (w *Worker) Serve(ctx context.Context, start bool) error {
	unlock, err := w.lock()
	if err != nil {
		return err
	}
	defer unlock()
	if err := w.Config.Power.Complete(); err != nil {
		return err
	}
	if w.ReadPower == nil {
		w.ReadPower = supply
	}
	j, err := joined(w.Paths)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c := &control{lastAction: time.Now(), worker: *w, started: time.Now().UTC(), ctx: ctx, stop: cancel, joined: j}
	c.power.Settings = w.Config.Power
	c.power.mainsOnly = w.Config.MainsPowerOnly
	l, err := transport.Listen(ControlSocket(w.Paths))
	if err != nil {
		return err
	}
	done := make(chan error, 1)
	c.mu.Lock()
	go func() { done <- transport.Serve(ctx, l, c) }()
	if start {
		err = c.available(false)
	} else {
		c.power.Supply = c.readSupply(false)
	}
	c.mu.Unlock()
	if err != nil {
		cancel()
	}
	w.pruneHistory()
	cleanup := time.NewTicker(time.Hour)
	defer cleanup.Stop()
	ticks := time.NewTicker(time.Second)
	defer ticks.Stop()
	for {
		select {
		case e := <-done:
			cancel()
			c.lockChange()
			c.inactive()
			joined, sDone := c.joining, c.setupDone
			c.mu.Unlock()
			if joined != nil {
				<-joined
			}
			if sDone != nil {
				<-sDone
			}
			return errors.Join(err, e)
		case <-cleanup.C:
			w.pruneHistory()
		case now := <-ticks.C:
			if !start {
				c.mu.Lock()
				if c.idle(now) {
					cancel()
				}
				c.mu.Unlock()
			}
			c.sample()
		}
	}
}

func (c *control) available(terminal bool) error {
	if c.proxy != nil {
		if !c.linkEnded() {
			return nil
		}
		// A non-pool SSH link exited; clean up the dead proxy so sq start reconnects.
		c.stopProxy()
	}
	w := c.worker
	if c.joined != nil {
		w.Config.Name = c.joined.WorkerName
	} else if w.Config.PoolOnly {
		return errors.New("join a pool first with sq join")
	}
	var problems []string
	c.outside(func() { problems = missing(w.Config, w.Paths.State) })
	if len(problems) > 0 {
		return errors.New(problems[0])
	}
	source := c.readSupply(true)
	if err := c.ctx.Err(); err != nil {
		return err
	}
	c.power.start(time.Now(), source, true)
	if terminal && c.power.Question != nil {
		c.terminalQuestion = c.power.Question.ID
	}
	p := newProxy(ModelName(w.Config.Model), w.Config.Slots)
	p.contextSize = w.Config.Context
	p.record = w.recordJob
	p.before = c.sample
	c.proxy = p
	c.apply()
	// Only stopProxy ends the link, so that a stop can still tell the hub its reason.
	ctx, cancel := context.WithCancel(context.WithoutCancel(c.ctx))
	c.disconnect = cancel
	done := make(chan struct{})
	c.linkDone = done
	go c.link(ctx, w, p, c.joined != nil, done)
	return nil
}

func (c *control) link(ctx context.Context, w Worker, p *proxy, joined bool, done chan struct{}) {
	defer close(done)
	for {
		err := w.link(ctx, p, joined)
		p.clearJobs()
		p.accepted.Store(false)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			w.say("Connection ended: %v", err)
		}
		p.offline.Store(true)
		// A forced SSH command can ask for hardware confirmation. Never retry it unattended.
		if !joined {
			p.halt()
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Second):
		}
	}
}

func (c *control) stopProxy() {
	if p := c.proxy; p != nil {
		hadWork := p.hasJobs() || p.activeRequests() > 0
		if hadWork {
			p.setReason(llm.Inactive, "", llm.ReasonStopped)
		}
		c.outside(func() {
			if hadWork {
				p.stopCycle()
				p.waitFinished(c.linkDone, 2*time.Second)
			}
			c.disconnect()
			p.halt()
			<-c.linkDone
		})
		c.proxy = nil
	}
	c.power.active, c.power.manual, c.power.waiting = false, false, false
	c.power.Question = nil
	c.lastPhase = ""
	c.closePrompt()
}

func (c *control) inactive() {
	c.stopProxy()
	if c.testing() && c.cancelSetup != nil {
		c.cancelSetup()
		if done := c.setupDone; done != nil {
			c.outside(func() { <-done })
		}
	}
}

func (c *control) listening() bool {
	return c.notify || time.Now().Before(c.observer) || c.power.Question != nil && c.power.Question.ID == c.terminalQuestion
}

func (c *control) sample() {
	c.lockChange()
	defer c.mu.Unlock()
	if c.ctx.Err() != nil {
		return
	}
	s := c.readSupply(false)
	c.power.sample(time.Now(), s, true)
	c.apply()
}

func (c *control) apply() {
	p := c.proxy
	if p == nil {
		return
	}
	c.checkListener()
	if reason := c.power.reason(); reason != "" {
		code := llm.ReasonPower
		if c.power.manual {
			code = ""
		}
		p.setReason(llm.Paused, reason, code)
		if p.cycle.Load() != nil {
			c.outside(p.halt)
		}
		p.setReason(llm.Paused, reason, code)
	} else if p.cycle.Load() == nil && !c.linkEnded() {
		p.enable(context.WithoutCancel(c.ctx), c.worker) // stopProxy ends it
	}
	c.events()
}

func (c *control) status() Status {
	w := c.worker.Config
	var setupCopy *setup.Progress
	if c.setup != nil {
		cp := *c.setup
		setupCopy = &cp
	}
	s := Status{Name: w.Name, Model: ModelName(w.Model), Started: c.started, Joined: c.joined, Setup: setupCopy, State: llm.Inactive,
		Phase: "inactive", Power: c.power.PowerState, Manual: c.power.manual}
	if s.Joined != nil {
		s.Name = s.Joined.WorkerName
	}
	if p := c.proxy; p != nil {
		s.Jobs = p.running()
		s.Hub, s.Loaded = p.accepted.Load(), p.loaded.Load()
		s.State, s.Detail = p.state(), p.current.Load().detail
		s.Phase = map[llm.MachineState]string{llm.Inactive: "inactive", llm.Paused: "paused", llm.Available: "available", llm.Loading: "loading", llm.Working: "working", llm.Problem: "problem"}[s.State]
		if p.offline.Load() && !s.Hub && (s.Phase == "available" || s.Phase == "inactive") {
			s.State = llm.Problem
			s.Phase = "problem"
			if c.joined == nil {
				s.Detail = "Hub connection lost. Run sq start to reconnect."
			} else {
				s.Detail = "Check the hub connection and restart the worker."
			}
		}
	}
	return s
}

// A shell command can start the control socket and then fail or be
// cancelled. No service is needed after the last observer leaves.
func (c *control) idle(now time.Time) bool {
	return c.proxy == nil && c.joining == nil && c.changing == nil && c.cancelSetup == nil && !now.Before(c.observer) && now.Sub(c.lastAction) > 30*time.Second
}
