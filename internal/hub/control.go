package hub

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/worker"
)

// AskStatus asks the running hub of this computer. Without one, the error is transport.ErrNotRunning.
func AskStatus(ctx context.Context, paths config.Paths) ([]Machine, error) {
	var machines []Machine
	err := transport.Ask(ctx, ControlSocket(paths), http.MethodGet, "/status", &machines)
	return machines, err
}

// AskReloadPool asks the running hub to re-read its pool listener configuration.
func AskReloadPool(ctx context.Context, paths config.Paths) error {
	return transport.Ask(ctx, ControlSocket(paths), http.MethodPost, "/pool/reload", nil)
}

// AskRemoveWorker tells the running hub to disconnect a removed pool worker and reclaim its jobs.
func AskRemoveWorker(ctx context.Context, paths config.Paths, name string) error {
	return transport.Ask(ctx, ControlSocket(paths), http.MethodPost, "/pool/remove?name="+name, nil)
}

// AskResumeWorker clears a quarantined machine's Problem state so the hub sends it work again.
func AskResumeWorker(ctx context.Context, paths config.Paths, name string) error {
	return transport.Ask(ctx, ControlSocket(paths), http.MethodPost, "/pool/resume?name="+name, nil)
}

// AskReloadOrder tells the running hub to reload the saved machine priority order.
func AskReloadOrder(ctx context.Context, paths config.Paths) error {
	return transport.Ask(ctx, ControlSocket(paths), http.MethodPost, "/machines/order", nil)
}

func Paused(ctx context.Context, p config.Paths) (bool, error) {
	var paused bool
	err := transport.Ask(ctx, ControlSocket(p), "GET", "/paused", &paused)
	return paused, err
}

func Start(ctx context.Context, p config.Paths) error {
	return worker.EnsureBackground(ctx, "hub", "run", func(ctx context.Context) error {
		_, err := Paused(ctx, p)
		return err
	})
}

func Stop(ctx context.Context, p config.Paths) error {
	return worker.StopBackground(ctx, ControlSocket(p), filepath.Join(p.State, "hub.lock"))
}

func Pause(ctx context.Context, p config.Paths, paused bool) error {
	path := "/resume"
	if paused {
		path = "/pause"
	}
	return transport.Ask(ctx, ControlSocket(p), "POST", path, nil)
}

func checkPoolListeners(ctx context.Context, paths config.Paths) error {
	if err := AskReloadPool(ctx, paths); err != nil {
		return err
	}
	links, err := Networks(ctx, paths)
	if err != nil {
		return err
	}
	for _, l := range links {
		if l.Blocked {
			return errors.New("choose a free port with sq hub listen ADDRESS:PORT")
		}
	}
	return nil
}

// IssueInvite verifies the hub's listeners and creates a single-use invite.
// Only an explicit sq hub listen --public allows a non-private address.
func IssueInvite(ctx context.Context, paths config.Paths, store *pool.Store, reserved []string, name string) (pool.Invitation, error) {
	if err := checkPoolListeners(ctx, paths); err != nil {
		return pool.Invitation{}, err
	}
	state, err := store.HubState()
	if err != nil {
		return pool.Invitation{}, err
	}
	inv, err := store.IssueInvite(name, reserved, time.Now(), !state.Public)
	if err != nil {
		return pool.Invitation{}, err
	}
	if state.Listen == "" {
		if err := checkPoolListeners(ctx, paths); err != nil {
			return pool.Invitation{}, err
		}
	}
	return inv, nil
}
