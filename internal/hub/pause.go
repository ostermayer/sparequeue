package hub

import (
	"errors"
	"time"

	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
)

const maxPauseHold = 30 * time.Minute

func (h *Hub) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

func (h *Hub) pauseGrace() time.Duration {
	if h.PauseGrace > 0 {
		return h.PauseGrace
	}
	return queue.PauseGrace
}

func canBePause(err error) bool {
	return !errors.Is(err, llm.ErrContextFull) &&
		!errors.Is(err, llm.ErrTooLong) &&
		!errors.Is(err, llm.ErrIdle) &&
		!errors.Is(err, llm.ErrModelChanged)
}

func (h *Hub) isEnrolled(name string, rt *poolRuntime) bool {
	if name == "" {
		return false
	}
	if h.Config.Has(name) {
		return true
	}
	if rt != nil && rt.store != nil {
		if workers, err := rt.store.Workers(); err == nil {
			for _, w := range workers {
				if w.Name == name {
					return true
				}
			}
		}
	}
	return false
}

func (h *Hub) workerSlots(name string, rt *poolRuntime) int {
	for _, m := range h.Config.Workers {
		if m.Name == name {
			return max(m.Slots, 1)
		}
	}
	if rt != nil && rt.store != nil {
		if workers, err := rt.store.Workers(); err == nil {
			for _, w := range workers {
				if w.Name == name {
					return max(w.Slots, 1)
				}
			}
		}
	}
	return 1
}

// reconcilePauses clears reservations whose pausing worker was removed, changed model, went inactive,
// or stayed gone longer than PauseGrace (including after a hub restart).
func (h *Hub) reconcilePauses(board *board, rt *poolRuntime) {
	if h.Store == nil {
		return
	}
	paused, err := h.Store.PausedJobs()
	if err != nil || len(paused) == 0 {
		return
	}
	now := h.now()
	grace := h.pauseGrace()
	for _, p := range paused {
		if h.pauseShouldExpire(p, board, rt, now, grace) {
			_ = h.Store.ClearPause(p)
		}
	}
}

func (h *Hub) pauseShouldExpire(p queue.PausedJob, board *board, rt *poolRuntime, now time.Time, grace time.Duration) bool {
	since := p.At
	if since.IsZero() {
		since = board.started
	}
	if !since.IsZero() && now.Sub(since) >= maxPauseHold {
		return true
	}
	if p.Worker == "" {
		return !since.IsZero() && now.Sub(since) >= grace
	}
	if !h.isEnrolled(p.Worker, rt) {
		return true
	}
	st, goneSince, ok := board.snapshot(p.Worker)
	if !ok {
		return true
	}
	if st.State == llm.Inactive {
		return true
	}
	if st.State != llm.Gone && st.State != llm.Problem {
		return st.Model != "" && st.Model != p.Model
	}
	if goneSince.IsZero() {
		goneSince = board.started
	}
	return !goneSince.IsZero() && now.Sub(goneSince) >= grace
}
