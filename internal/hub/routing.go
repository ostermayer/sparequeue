package hub

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
)

const startupReconnectGrace = 30 * time.Second

func (h *Hub) ableNames(b *board, rt *poolRuntime) queue.AbleWorkers {
	return func(wanted string, minContext int, prefer string) []string {
		workers := b.ableWorkers(wanted, "", minContext, func(worker, model string) bool {
			ok, _ := h.allowsModel(worker, model, rt)
			return ok
		})
		var names []string
		for _, m := range workers {
			names = append(names, m.Name)
		}
		if prefer != "" && !slices.Contains(names, prefer) && h.awaitingStartupReconnect(b, rt, prefer, wanted) {
			names = append(names, prefer)
		}
		return names
	}
}

func (b *board) awaitingFirstConnect(name string) bool {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	if b.now().Sub(b.started) >= startupReconnectGrace {
		return false
	}
	for _, e := range b.entries {
		if e.name == name {
			return !e.seenOnline && !e.health.quarantined && (e.last.State == "" || e.last.State == llm.Gone)
		}
	}
	return false
}

// During the first 30s after hub start, an enrolled pool worker that has not connected yet
// counts as able for its own preference so retries survive hub restart.
func (h *Hub) awaitingStartupReconnect(b *board, rt *poolRuntime, name, wanted string) bool {
	if rt == nil || rt.store == nil || h.Config.Has(name) || !b.awaitingFirstConnect(name) {
		return false
	}
	workers, err := rt.store.Workers()
	if err != nil {
		return false
	}
	for _, w := range workers {
		if w.Name == name {
			return wanted == "" || w.AllowsModel(wanted)
		}
	}
	return false
}

func (h *Hub) checkPreferences(b *board, rt *poolRuntime) {
	if h.Store == nil {
		return
	}
	// The first status poll has not run yet. Let connected workers keep their retries.
	jobs, err := h.Store.List()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(rt.ctx, 2*time.Second)
	defer cancel()
	checked := map[string]bool{}
	able := h.ableNames(b, rt)
	for _, job := range jobs {
		name := job.PreferWorker
		if job.Phase != queue.Waiting || name == "" {
			continue
		}
		if !checked[name] {
			h.pollPreference(ctx, b, name)
			checked[name] = true
		}
		if !slices.Contains(able(job.Wanted, job.MinContext, name), name) {
			if err := h.Store.ClearPreference(job.Name, name); err != nil && h.Out != nil {
				fmt.Fprintln(h.Out, err)
			}
		}
	}
}

func (h *Hub) pollPreference(ctx context.Context, b *board, name string) {
	if st, _, ok := b.snapshot(name); ok && st.State == llm.Gone && !b.isQuarantined(name) {
		client := h.client(name)
		if status, err := client.Status(ctx); err == nil {
			b.setStatus(name, status)
		}
		client.HTTP.CloseIdleConnections()
	}
}
