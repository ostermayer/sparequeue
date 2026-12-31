package hub

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/worker"
)

// poolRuntime manages the hub's TLS listener and dynamically joined workers.
type poolRuntime struct {
	hub     *Hub
	board   *board
	store   *pool.Store
	server  *pool.Server
	ctx     context.Context
	running *sync.WaitGroup

	reloadMu    sync.Mutex
	mu          sync.Mutex
	workers     map[string]context.CancelFunc
	listeners   map[string]*poolListener
	beforeStart func(name string) // test hook for join vs remove races
}

func (h *Hub) startPool(ctx context.Context, b *board, running *sync.WaitGroup) (*poolRuntime, error) {
	store, err := pool.Open(h.Paths.State)
	if err != nil {
		return nil, err
	}
	rt := &poolRuntime{
		hub:     h,
		board:   b,
		store:   store,
		ctx:     ctx,
		running: running,
		workers: map[string]context.CancelFunc{},
	}
	rt.setupServer()
	rt.setupActions()
	if err := rt.startEnrolled(); err != nil {
		return nil, err
	}
	if err := rt.reload(); err != nil {
		return nil, err
	}
	return rt, nil
}

// Every slot reconciles reservations, so even the first must see the full board.
func (rt *poolRuntime) startEnrolled() error {
	h, b := rt.hub, rt.board
	enrolled, err := rt.store.Workers()
	if err != nil {
		return err
	}
	for _, w := range enrolled {
		if h.Config.Has(w.Name) {
			return fmt.Errorf("worker %q appears in both config and pool. Remove one entry", w.Name)
		}
		b.add(w.Name)
	}
	if err := b.reloadOrder(h.Paths.State); err != nil && h.Out != nil {
		fmt.Fprintln(h.Out, err)
	}
	h.restoreAlerts(b)
	h.checkPreferences(b, rt)
	for _, w := range enrolled {
		rt.startWorker(w.Name, max(w.Slots, 1))
	}
	return nil
}

func (rt *poolRuntime) setupServer() {
	h, store, ctx := rt.hub, rt.store, rt.ctx
	rt.server = &pool.Server{
		Store:    store,
		Reserved: h.staticNames,
		Socket:   func(name string) string { return worker.HubSocket(h.Paths, name) },
		OnJoin: func(w pool.EnrolledWorker) {
			fmt.Fprintf(h.Out, "Worker %s joined the pool. It will see the code of the jobs it claims.\n", w.Name)
			rt.startWorker(w.Name, max(w.Slots, 1))
		},
		OnPending: func(p pool.PendingSummary) {
			name, addr := text.Line(p.Name), text.Line(p.Address)
			fmt.Fprintf(h.Out, "%s from %s wants to join. Approve in sq invite, sq ui, or sq workers accept %s CODE.\n", name, addr, name)
			h.notify(ctx, fmt.Sprintf("%s wants to join", name))
		},
		OnUsedInvite: func(a pool.UsedInviteAlert) {
			name, addr := text.Line(a.Name), text.Line(a.Address)
			fmt.Fprintf(h.Out, "Someone used an invite: %s from %s\n", name, addr)
			h.notify(ctx, fmt.Sprintf("Someone used an invite: %s from %s", name, addr))
		},
	}
}

func (rt *poolRuntime) setupActions() {
	h, store, b := rt.hub, rt.store, rt.board
	b.onOrder = func() error { return b.reloadOrder(h.Paths.State) }
	b.onReload = rt.reload
	b.network = rt.network
	b.onRemove = rt.removeWorker
	b.onPending = func() (PendingState, error) {
		p, err := store.Pending(h.now())
		if err != nil {
			return PendingState{}, err
		}
		a, err := store.UsedAlerts(h.now())
		return PendingState{Pending: p, Alerts: a}, err
	}
	b.onAccept = func(name, code string) (pool.EnrolledWorker, error) {
		w, _, err := store.AcceptPending(name, code, h.staticNames(), h.now())
		if err != nil {
			return pool.EnrolledWorker{}, err
		}
		fmt.Fprintf(h.Out, "Worker %s approved and joined the pool. It will see the code of the jobs it claims.\n", w.Name)
		rt.startWorker(w.Name, max(w.Slots, 1))
		return w, nil
	}
	b.onRefuse = rt.refuse
}

func (rt *poolRuntime) refuse(name string) error {
	refused, err := rt.store.RefusePending(name, rt.hub.now())
	if err != nil {
		return err
	}
	if !refused {
		return fmt.Errorf("no pending worker named %q", name)
	}
	return nil
}

func (h *Hub) staticNames() []string {
	names := make([]string, len(h.Config.Workers))
	for i, w := range h.Config.Workers {
		names[i] = w.Name
	}
	return names
}

func (rt *poolRuntime) startWorker(name string, slots int) {
	if rt.beforeStart != nil {
		rt.beforeStart(name)
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if _, exists := rt.workers[name]; exists {
		return
	}
	// Re-check enrollment under rt.mu so a concurrent removeWorker cannot leave a ghost entry.
	if rt.store != nil && !rt.hub.isEnrolled(name, rt) {
		rt.board.remove(name)
		return
	}
	wCtx, cancel := context.WithCancel(rt.ctx)
	rt.workers[name] = cancel
	if rt.board.add(name) {
		rt.saveEnrollmentOrder()
	}
	for range max(slots, 1) {
		rt.running.Go(func() { rt.hub.serveSlot(wCtx, name, rt.board, rt) })
	}
	rt.running.Go(func() { rt.hub.watchMachine(wCtx, name, rt.board) })
}

func (rt *poolRuntime) removeWorker(name string) error {
	if rt.hub.Config.Has(name) {
		return fmt.Errorf("worker %q belongs to the configuration", name)
	}
	rt.mu.Lock()
	cancel := rt.workers[name]
	delete(rt.workers, name)
	rt.board.remove(name)
	rt.mu.Unlock()

	rt.server.Disconnect(name)
	if cancel != nil {
		cancel()
	}
	if rt.hub.Store != nil {
		_ = rt.hub.Store.ReleasePausedBy(name)
		_ = rt.hub.Store.ClearPreferWorker(name)
		// Otherwise a removed machine stays a problem until the next regular check.
		rt.hub.checkAlerts(rt.ctx, rt.board, rt)
	}
	return nil
}

func (rt *poolRuntime) reload() error {
	rt.reloadMu.Lock()
	defer rt.reloadMu.Unlock()
	state, err := rt.store.HubState()
	if err != nil {
		return err
	}
	addresses := state.Addresses()
	if len(addresses) > pool.MaxAddresses {
		return fmt.Errorf("too many pool addresses")
	}
	for _, a := range addresses {
		if _, _, err := pool.ValidateListen(a, state.Public, true); err != nil {
			return err
		}
	}
	if rt.listeners == nil {
		rt.listeners = make(map[string]*poolListener)
	}
	for addr, l := range rt.listeners {
		if !slices.Contains(addresses, addr) {
			l.stop()
			delete(rt.listeners, addr)
		}
	}
	for _, a := range addresses {
		if rt.listeners[a] != nil {
			continue
		}
		ctx, cancel := context.WithCancel(rt.ctx)
		l := &poolListener{address: a, cancel: cancel, done: make(chan struct{}), ready: make(chan struct{})}
		rt.listeners[a] = l
		rt.running.Go(func() {
			defer close(l.done)
			l.run(ctx, rt.server, addressPresent, 3*time.Second)
		})
		<-l.ready
		if state.Public {
			fmt.Fprintf(rt.hub.Out, "Warning: public pool listener configured on %s\n", a)
		}
	}
	return nil
}

func (rt *poolRuntime) close() {
	rt.reloadMu.Lock()
	for _, l := range rt.listeners {
		l.stop()
	}
	rt.reloadMu.Unlock()
	rt.mu.Lock()
	for name, cancel := range rt.workers {
		cancel()
		delete(rt.workers, name)
	}
	rt.mu.Unlock()
}
