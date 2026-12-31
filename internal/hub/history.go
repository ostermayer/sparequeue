package hub

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/history"
)

const historyCheckInterval = time.Hour

// RunHistoryPrune applies the active history limits and logs one line per cleared job.
func (h *Hub) RunHistoryPrune() {
	if h.Store == nil {
		return
	}
	settings, err := history.LoadSettings(h.Paths.State, h.historyFallback())
	if err != nil {
		if h.Out != nil {
			fmt.Fprintf(h.Out, "History settings error: %v\n", err)
		}
		return
	}
	quarantined, err := history.PrepareCounts(h.Paths.State)
	if quarantined != "" && h.Out != nil {
		fmt.Fprintf(h.Out, "Moved damaged model counts to %s.\n", filepath.Base(quarantined))
	}
	if err != nil {
		if h.Out != nil {
			fmt.Fprintf(h.Out, "History counts error: %v\n", err)
		}
		return
	}
	cleared, err := h.Store.PruneHistory(settings)
	if h.Out == nil {
		return
	}
	for _, one := range cleared {
		fmt.Fprintf(h.Out, "Cleared history job %s (%s).\n", one.Name, one.Reason)
	}
	if err != nil {
		fmt.Fprintf(h.Out, "History cleanup error: %v\n", err)
	}
}

// WatchHistory runs RunHistoryPrune at start and then every hour until ctx ends.
func (h *Hub) WatchHistory(ctx context.Context) {
	h.watchHistoryEvery(ctx, historyCheckInterval)
}

func (h *Hub) watchHistoryEvery(ctx context.Context, interval time.Duration) {
	h.RunHistoryPrune()
	if interval <= 0 {
		interval = historyCheckInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			h.RunHistoryPrune()
		}
	}
}

func (h *Hub) historyFallback() config.History {
	return h.Config.History
}
