package worker

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/text"
)

type phase struct {
	code   llm.Reason
	state  llm.MachineState
	detail string
}

// One goroutine owns the model, including the time between requests. Pause
// cancels the whole cycle without closing the link or the control socket.
type cycle struct {
	failure  llm.Reason
	ctx      context.Context
	cancel   context.CancelFunc
	done     chan struct{}
	demand   chan chan *model
	released chan struct{}
	active   atomic.Int64
}

func (c *cycle) reserve(slots int64) bool {
	for n := c.active.Load(); n < slots; n = c.active.Load() {
		if c.active.CompareAndSwap(n, n+1) {
			return true
		}
	}
	return false
}

func (p *proxy) set(state llm.MachineState, detail string) {
	p.setReason(state, detail, "")
}
func (p *proxy) setReason(state llm.MachineState, detail string, code llm.Reason) {
	p.current.Store(&phase{code, state, text.Cut(text.Line(detail), 512)})
}

func (p *proxy) stopCycle() {
	if old := p.cycle.Swap(nil); old != nil {
		old.cancel()
		<-old.done
	}
}

func (p *proxy) halt() {
	p.stopCycle()
	p.clearJobs()
}

func (p *proxy) enable(ctx context.Context, w Worker) {
	child, cancel := context.WithCancel(ctx)
	c := &cycle{ctx: child, cancel: cancel, done: make(chan struct{}), demand: make(chan chan *model), released: make(chan struct{}, 1)}
	p.set(llm.Loading, "Checking files")
	p.cycle.Store(c)
	go func() {
		defer close(c.done)
		defer cancel()
		if err := c.run(&w, p); err != nil && child.Err() == nil {
			p.setReason(llm.Problem, err.Error(), c.failure)
			p.clearJobs()
		}
	}()
}

func (c *cycle) run(w *Worker, p *proxy) error {
	c.failure = llm.ReasonSandboxFailed
	spec, err := w.spec()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(c.ctx)
	keepAwake(ctx)
	err = w.verify(ctx, spec, false, func(msg string) { p.set(llm.Loading, msg) })
	cancel()
	if err != nil {
		return err
	}
	p.set(llm.Available, "")
	var m *model
	var died <-chan struct{}
	var idle <-chan time.Time
	var sleep context.CancelFunc
	unload := func() {
		if m != nil {
			if err := m.stop(); err != nil {
				w.say("Model shutdown: %v", err)
			}
			m = nil
			died = nil
			p.loaded.Store(false)
		}
		if sleep != nil {
			sleep()
			sleep = nil
		}
		idle = nil
	}
	defer unload()
	for {
		select {
		case <-c.ctx.Done():
			return nil
		case <-died:
			c.failure = llm.ReasonModelCrashed
			<-m.guardDone
			if m.limit != nil {
				c.failure = llm.ReasonMachineProblem
				return m.limit
			}
			return m.failure()
		case <-idle:
			idle = nil
			if c.active.Load() == 0 {
				p.clearJobs()
				unload()
			}
		case <-c.released:
			if c.active.Load() == 0 && m != nil {
				if p.hasJobs() {
					// A dropped link may lose /finished. Bound a forgotten job.
					if idle == nil {
						idle = time.After(max(time.Minute, w.Config.Idle()))
					}
					continue
				}
				if sleep != nil {
					sleep()
					sleep = nil
				}
				if w.Config.Idle() == 0 {
					unload()
				} else {
					idle = time.After(w.Config.Idle())
				}
			}
		case reply := <-c.demand:
			idle = nil
			if sleep == nil {
				sleep = holdAwake(c.ctx)
			}
			if m == nil {
				p.set(llm.Loading, "Loading model")
				c.failure = llm.ReasonSandboxFailed
				// An available worker can sit for days. Recheck the tested files before a cold load.
				if err := w.verify(c.ctx, spec, false, func(msg string) { p.set(llm.Loading, msg) }); err != nil {
					return err
				}
				c.failure = llm.ReasonModelCrashed
				m, err = w.launch(c.ctx, spec)
				if err != nil {
					return err
				}
				died = m.done
				p.loaded.Store(true)
				p.set(llm.Available, "")
			}
			reply <- m
		}
	}
}

func (c *cycle) acquire(ctx context.Context) *model {
	reply := make(chan *model, 1)
	select {
	case <-ctx.Done():
		return nil
	case <-c.ctx.Done():
		return nil
	case c.demand <- reply:
	}
	select {
	case <-ctx.Done():
		return nil
	case <-c.ctx.Done():
		return nil
	case m := <-reply:
		return m
	}
}

// The caller releases the inhibitor on idle or cancellation during a load.
func holdAwake(parent context.Context) context.CancelFunc {
	ctx, cancel := context.WithCancel(parent)
	keepAwake(ctx)
	return cancel
}
