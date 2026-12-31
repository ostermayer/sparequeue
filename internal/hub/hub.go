// Package hub gives the waiting jobs to free workers.
package hub

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sync"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/worker"
)

// Hub runs the queue on this computer.
type Hub struct {
	Config     config.Hub
	Paths      config.Paths
	Store      *queue.Store
	Out        io.Writer
	Poll       time.Duration                       // between two looks at a worker and at the queue
	Rest       time.Duration                       // of a slot after a job was interrupted
	PauseGrace time.Duration                       // 0 uses queue.PauseGrace
	AlertPoll  time.Duration                       // 0 uses alertCheckInterval (30s)
	OrderHold  time.Duration                       // 0 uses DefaultOrderHold (10s)
	Now        func() time.Time                    // nil uses time.Now
	Notify     func(ctx context.Context, s string) // nil uses worker.Notify
}

const (
	DefaultPoll     = 3 * time.Second
	DefaultRest     = 30 * time.Second
	maxBackoffShift = 4 // up to 16x Rest after consecutive zero-progress failures
)

// ControlSocket is where a running hub answers `status`.
func ControlSocket(paths config.Paths) string { return filepath.Join(paths.Run, "hub.sock") }

// Run works until ctx ends. Interrupted jobs stay in the queue, and the next start continues them.
func (h *Hub) Run(ctx context.Context) error {
	if err := errors.Join(files.PrivateFolder(h.Paths.State), files.PrivateFolder(h.Paths.Run)); err != nil {
		return err
	}
	// Lock in State so two hubs with different runtime dirs cannot share one job store.
	lock, err := files.Lock(filepath.Join(h.Paths.State, "hub.lock"))
	if errors.Is(err, files.ErrLocked) {
		return errors.New("a hub already runs here")
	} else if err != nil {
		return err
	}
	defer lock.Close()
	h.Store.Limits = h.Config.Limits
	if h.Now != nil {
		h.Store.Now = h.Now
	}
	if h.Out != nil {
		h.Store.OnRecoverWarn = func(msg string) { fmt.Fprintln(h.Out, msg) }
	}
	if err := h.Store.Recover(); err != nil {
		return err
	}
	return h.serve(ctx)
}

func (h *Hub) serve(ctx context.Context) error {
	board := newBoardWithClock(h.Config.Workers, h.now)
	listener, err := transport.Listen(ControlSocket(h.Paths))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	board.stop = cancel
	var running sync.WaitGroup
	rt, err := h.startPool(ctx, board, &running)
	if err != nil {
		cancel()
		_ = listener.Close()
		running.Wait()
		return err
	}
	rt.startConfigured()
	// Keep the hub lock until the socket and all job locks are released.
	err = transport.Serve(ctx, listener, board)
	cancel()
	rt.close()
	running.Wait()
	return err
}

func (rt *poolRuntime) startConfigured() {
	h, board, ctx, running := rt.hub, rt.board, rt.ctx, rt.running
	board.onResume = func(name string) error {
		if !board.resumeWorker(name) {
			return fmt.Errorf("unknown worker %q", name)
		}
		h.checkAlerts(ctx, board, rt)
		return nil
	}
	fmt.Fprintf(h.Out, "The hub runs with %d workers in its configuration.\n", len(h.Config.Workers))
	running.Go(func() { h.WatchHistory(ctx) })
	running.Go(func() { h.watchAlerts(ctx, board, rt) })
	for _, machine := range h.Config.Workers {
		for range machine.Slots {
			running.Go(func() { h.serveSlot(ctx, machine.Name, board, rt) })
		}
		running.Go(func() { h.watchMachine(ctx, machine.Name, board) })
	}
}

func (h *Hub) client(name string) *llm.Client {
	return &llm.Client{
		HTTP:      transport.Client(worker.HubSocket(h.Paths, name)),
		MaxAnswer: h.Config.Limits.AnswerBytes(), Idle: h.Config.Limits.Idle(),
	}
}

func (h *Hub) allowsModel(workerName, model string, rt *poolRuntime) (allowed, pinned bool) {
	for _, m := range h.Config.Workers {
		if m.Name == workerName {
			return m.AllowsModel(model), len(m.Models) > 0 && m.AllowsModel(model)
		}
	}
	if rt != nil && rt.store != nil {
		if workers, err := rt.store.Workers(); err == nil {
			for _, w := range workers {
				if w.Name == workerName {
					return w.AllowsModel(model), w.PinsModel(model)
				}
			}
		}
	}
	return false, false
}

// schedulable reports whether a worker state can accept a job claim.
func schedulable(state llm.MachineState) bool {
	switch state {
	case llm.Ready, llm.Available, llm.Asleep, llm.Working:
		return true
	default:
		return false
	}
}

func (h *Hub) watchAlerts(ctx context.Context, b *board, rt *poolRuntime) {
	h.checkAlerts(ctx, b, rt)
	interval := h.AlertPoll
	if interval <= 0 {
		interval = alertCheckInterval
	}
	for pause(ctx, interval) {
		h.checkAlerts(ctx, b, rt)
	}
}

// watchMachine only keeps the view for the user up to date.
func (h *Hub) watchMachine(ctx context.Context, name string, board *board) {
	client := h.client(name)
	defer client.HTTP.CloseIdleConnections()
	for {
		status, err := client.Status(ctx)
		if err != nil {
			status = llm.Status{State: llm.Gone}
		}
		if board.setStatus(name, status) {
			_ = h.Store.ClearPreferWorker(name)
		}
		if !pause(ctx, h.Poll) {
			return
		}
	}
}

// serveSlot does one job after the other on one slot of a worker.
func (h *Hub) serveSlot(ctx context.Context, name string, board *board, rt *poolRuntime) {
	client := h.client(name)
	defer client.HTTP.CloseIdleConnections()
	failStreak := 0
	for {
		wait := h.Poll
		h.reconcilePauses(board, rt)
		if board.isQuarantined(name) {
			if !pause(ctx, wait) {
				return
			}
			continue
		}
		// Ask again right before each job, because another model may be connected now.
		if status, err := client.Status(ctx); err == nil && schedulable(status.State) {
			board.setStatus(name, status)
			allowed, pinned := h.allowsModel(name, status.Model, rt)
			if allowed {
				worked, progressed, retryable, err := h.workNextWith(ctx, name, status.Model, pinned, status.Context, h.workerSlots(name, rt), client, board, rt)
				switch {
				case ctx.Err() != nil:
					return
				case progressed:
					failStreak = 0
					if err != nil {
						fmt.Fprintf(h.Out, "%s: %v\n", name, err)
						wait = h.Rest
					} else if retryable {
						wait = h.Poll
					} else {
						wait = 0
					}
				case retryable:
					// Back off on zero-progress retryable returns so a looping worker cannot starve healthy workers.
					failStreak = min(failStreak+1, maxBackoffShift+1)
					wait = h.Rest << (failStreak - 1)
				case err != nil:
					fmt.Fprintf(h.Out, "%s: %v\n", name, err)
					failStreak = min(failStreak+1, maxBackoffShift+1)
					wait = h.Rest << (failStreak - 1)
				case worked:
					failStreak = 0
					wait = 0
				}
			}
		}
		if !pause(ctx, wait) {
			return
		}
	}
}

func pause(ctx context.Context, duration time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(duration):
		return true
	}
}
