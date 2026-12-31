package ui

import (
	"context"
	"errors"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/history"
	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/watch"
)

// SeenMarker marks an ended job as opened by a human so the "new" badge clears.
type SeenMarker interface {
	MarkSeen(job string) error
}

// RetryController queues a failed or ended job to try again.
type RetryController interface {
	RetryJob(ctx context.Context, name string, opts queue.RetryOptions) error
}

// HistorySettingsLoader reads active history settings without walking ended job folders.
type HistorySettingsLoader interface {
	LoadHistorySettings(ctx context.Context) (config.History, error)
}

// HistoryPruneCounter reports how many ended jobs or entries settings would clear right now.
type HistoryPruneCounter interface {
	WouldPruneHistory(ctx context.Context, role watch.Role, settings config.History) (int, error)
}

// HistoryController reads and updates rolling history settings and clears ended history.
type HistoryController interface {
	HistorySummary(ctx context.Context, role watch.Role) (queue.HistorySummary, error)
	SaveHistorySettings(ctx context.Context, settings config.History) error
	ClearHistory(ctx context.Context, role watch.Role) (int, error)
}

// ConfirmedHistoryClearer clears only the exact job or worker entries shown in the prompt.
type ConfirmedHistoryClearer interface {
	ClearHistoryConfirmed(ctx context.Context, role watch.Role, confirmed []history.Reference) (int, error)
}

// MachineOrderController is an optional interface implemented by Local for reordering hub machines.
type MachineOrderController interface {
	MoveMachine(ctx context.Context, known []string, name string, delta int) ([]string, error)
}

func (l Local) MoveMachine(ctx context.Context, known []string, name string, delta int) ([]string, error) {
	if l.Paths.State == "" {
		return nil, errors.New("state folder is not configured")
	}
	order, err := hub.MoveMachineStep(l.Paths.State, known, name, delta)
	if err != nil {
		return nil, err
	}
	if err := hub.AskReloadOrder(ctx, l.Paths); err != nil && !errors.Is(err, transport.ErrNotRunning) {
		return nil, err
	}
	return order, nil
}

// JobPinController changes the target machine (--on WORKER, or "" for Any) of a waiting job.
type JobPinController interface {
	SetJobWorker(ctx context.Context, name, worker string) error
}

func (l Local) SetJobWorker(_ context.Context, name, worker string) error {
	if l.Store == nil {
		return errors.New("machine routing is only available on the hub")
	}
	return l.Store.SetPinnedWorker(name, worker)
}

func (l Local) MarkSeen(job string) error {
	if l.Store == nil {
		return nil
	}
	return l.Store.MarkSeen(job)
}

func (l Local) RetryJob(_ context.Context, name string, opts queue.RetryOptions) error {
	if l.Store == nil {
		return errors.New("retry is only available on the hub")
	}
	return l.Store.RetryWith(name, opts)
}

func (l Local) historyFallback() config.History {
	if l.Watch != nil && l.Watch.Config != nil && l.Watch.Config.Hub != nil {
		return l.Watch.Config.Hub.History
	}
	return config.History{}
}

func (l Local) LoadHistorySettings(_ context.Context) (config.History, error) {
	return history.LoadSettings(l.Paths.State, l.historyFallback())
}

func (l Local) HistorySummary(_ context.Context, role watch.Role) (queue.HistorySummary, error) {
	settings, err := history.LoadSettings(l.Paths.State, l.historyFallback())
	if err != nil {
		return queue.HistorySummary{}, err
	}
	if role == watch.Hub && l.Store != nil {
		return l.Store.HistorySummary(settings)
	}
	if role == watch.Worker && l.Paths.State != "" {
		ws, err := history.OpenWorker(l.Paths.State)
		if err != nil {
			return queue.HistorySummary{Settings: settings}, err
		}
		sum, err := ws.Summary(settings)
		if err != nil {
			return queue.HistorySummary{Settings: settings}, err
		}
		return queue.HistorySummary{
			Settings:  sum.Settings,
			Count:     sum.Count,
			Bytes:     sum.Bytes,
			Confirmed: sum.Confirmed,
		}, nil
	}
	return queue.HistorySummary{Settings: settings}, nil
}

func (l Local) WouldPruneHistory(_ context.Context, role watch.Role, settings config.History) (int, error) {
	if role == watch.Hub && l.Store != nil {
		return l.Store.CountWouldPrune(settings)
	}
	if role == watch.Worker && l.Paths.State != "" {
		ws, err := history.OpenWorker(l.Paths.State)
		if err != nil {
			return 0, err
		}
		return ws.CountWouldPrune(settings)
	}
	return 0, nil
}

func (l Local) SaveHistorySettings(_ context.Context, settings config.History) error {
	if l.Paths.State == "" {
		return errors.New("state folder is not configured")
	}
	return history.SaveSettings(l.Paths.State, settings)
}

func (l Local) ClearHistory(_ context.Context, role watch.Role) (int, error) {
	if role == watch.Hub {
		if l.Store == nil {
			return 0, errors.New("history clear is only available on the hub")
		}
		cleared, err := l.Store.ClearHistory(false)
		return len(cleared), err
	}
	if l.Paths.State == "" {
		return 0, errors.New("state folder is not configured")
	}
	ws, err := history.OpenWorker(l.Paths.State)
	if err != nil {
		return 0, err
	}
	return ws.Clear()
}

func (l Local) ClearHistoryConfirmed(_ context.Context, role watch.Role, confirmed []history.Reference) (int, error) {
	if role == watch.Hub {
		if l.Store == nil {
			return 0, errors.New("history clear is only available on the hub")
		}
		cleared, err := l.Store.ClearHistoryConfirmed(confirmed, false)
		return len(cleared), err
	}
	if l.Paths.State == "" {
		return 0, errors.New("state folder is not configured")
	}
	ws, err := history.OpenWorker(l.Paths.State)
	if err != nil {
		return 0, err
	}
	return ws.ClearConfirmed(confirmed)
}
