package ui

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/ostermayer/sparequeue/internal/history"
	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/setup"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/watch"
	"github.com/ostermayer/sparequeue/internal/worker"
)

// PowerSettings mirrors the worker power preferences from docs/power.md.
type PowerSettings struct {
	OnBattery      string `json:"on_battery"`       // ask | pause | continue
	OnPower        string `json:"on_power"`         // resume | ask | wait
	StartOnBattery string `json:"start_on_battery"` // ask | no | yes
	MinBattery     int    `json:"min_battery"`      // 10..100
	AskSeconds     int    `json:"ask_seconds"`      // default 60
}

// DefaultPowerSettings returns the safe defaults for a worker.
func DefaultPowerSettings() PowerSettings {
	return PowerSettings{
		OnBattery:      "ask",
		OnPower:        "resume",
		StartOnBattery: "ask",
		MinBattery:     40,
		AskSeconds:     60,
	}
}

// PowerQuestion is an open user prompt when power changes on a laptop.
type PowerQuestion struct {
	ID       string    `json:"id"`
	Prompt   string    `json:"prompt"`
	Deadline time.Time `json:"deadline"`
}

// PowerState summarizes the current battery state, settings, and any open question.
type PowerState struct {
	HasBattery bool           `json:"has_battery"`
	OnBattery  bool           `json:"on_battery"`
	Percent    int            `json:"percent"`
	Settings   PowerSettings  `json:"settings"`
	Question   *PowerQuestion `json:"question,omitempty"`
}

// ModelChoice is one GGUF file offered in the model picker.
type ModelChoice struct {
	Name      string `json:"name"`
	Path      string `json:"path,omitempty"`
	Source    string `json:"source,omitempty"`
	Place     string `json:"place,omitempty"`
	External  bool   `json:"external,omitempty"`
	SizeBytes int64  `json:"size_bytes"`
	Fits      bool   `json:"fits"`
	Slow      bool   `json:"slow,omitempty"`
	Selected  bool   `json:"selected"`
}

// PoolInfo holds the worker's joined hub, pending join, or hub listener summary.
type PoolInfo struct {
	Joined         bool
	HubAddress     string
	HubFingerprint string
	WorkerName     string
	Listen         string
	Pending        *pool.PendingJoin
}

// WorkerDetails carries extra worker state for the join, model, power, and history views.
type WorkerDetails struct {
	Phase         string
	StateDetail   string
	Paused        bool
	Jobs          []watch.Running
	Pool          PoolInfo
	Power         PowerState
	Models        []ModelChoice
	Missing       []string
	Setup         *setup.Progress
	WorkerHistory []history.WorkerJob
}

// Controller is an optional interface implemented by Local for join, model, availability, and power actions.
type Controller interface {
	WorkerDetails(ctx context.Context) WorkerDetails
	JoinPool(ctx context.Context, invite string, allowPublic bool) (pool.JoinResult, error)
	LeavePool(ctx context.Context) error
	CreateInvite(ctx context.Context) (token, listenAddr string, expires time.Time, err error)
	SelectModel(ctx context.Context, name string) error
	SetAvailable(ctx context.Context, available bool) error
	PauseWorker(ctx context.Context, paused bool) error
	SetPower(ctx context.Context, settings PowerSettings) error
	AnswerQuestion(ctx context.Context, id, choice string) error
}

func (l Local) WorkerDetails(ctx context.Context) WorkerDetails {
	details := WorkerDetails{Power: PowerState{Settings: DefaultPowerSettings()}}
	observed := false
	if l.Paths.Run != "" {
		if st, err := worker.Observe(ctx, l.Paths); err == nil {
			details = detailsFromWorkerStatus(st)
			observed = true
		}
	}
	if !observed && l.Watch != nil && l.Watch.Config != nil && l.Watch.Config.Worker != nil {
		details = detailsFromWorkerStatus(worker.Inactive(ctx, l.Paths, *l.Watch.Config.Worker))
	}
	if l.Paths.State != "" {
		if ps, err := pool.Open(l.Paths.State); err == nil {
			if !details.Pool.Joined {
				if joined, err := ps.LoadJoined(); err == nil {
					details.Pool.Joined = true
					details.Pool.HubAddress = joined.HubAddress
					details.Pool.HubFingerprint = joined.HubFingerprint
					details.Pool.WorkerName = joined.WorkerName
					details.Pool.Pending = nil
				} else if details.Pool.Pending == nil {
					if pend, perr := ps.LoadPendingInfo(); perr == nil {
						details.Pool.Pending = &pend
					}
				}
			}
			if hs, err := ps.HubState(); err == nil {
				details.Pool.Listen = hs.Listen
			}
		}
		if ws, err := history.OpenWorker(l.Paths.State); err == nil {
			if list, err := ws.List(); err == nil {
				details.WorkerHistory = list
			}
		}
	}
	return details
}

func detailsFromWorkerStatus(st worker.Status) WorkerDetails {
	d := WorkerDetails{
		Phase:       st.Phase,
		StateDetail: st.Detail,
		Paused:      st.Manual || st.Phase == "paused",
		Power: PowerState{
			HasBattery: st.Power.HasBattery,
			OnBattery:  st.Power.OnBattery,
			Percent:    st.Power.Percent,
			Settings: PowerSettings{
				OnBattery:      st.Power.Settings.OnBattery,
				OnPower:        st.Power.Settings.OnPower,
				StartOnBattery: st.Power.Settings.StartOnBattery,
				MinBattery:     st.Power.Settings.MinBattery,
				AskSeconds:     st.Power.Settings.AskSeconds,
			},
		},
		Missing: slices.Clone(st.Missing),
	}
	if st.Setup != nil {
		cp := *st.Setup
		d.Setup = &cp
	}
	if st.Power.Question != nil {
		d.Power.Question = &PowerQuestion{
			ID:       st.Power.Question.ID,
			Prompt:   st.Power.Question.Prompt,
			Deadline: st.Power.Question.Deadline,
		}
	}
	if st.Joined != nil {
		d.Pool = PoolInfo{
			Joined:         true,
			HubAddress:     st.Joined.HubAddress,
			HubFingerprint: st.Joined.HubFingerprint,
			WorkerName:     st.Joined.WorkerName,
		}
	} else if st.Pending != nil {
		cp := *st.Pending
		d.Pool.Pending = &cp
	}
	for _, j := range st.Jobs {
		d.Jobs = append(d.Jobs, watch.Running{Name: j.Name, Since: j.Since})
	}
	for _, m := range st.Models {
		d.Models = append(d.Models, ModelChoice{
			Name: m.Name, Path: m.Path, Source: m.Source, Place: m.Place, External: m.External,
			SizeBytes: m.SizeBytes, Fits: m.Fits, Slow: m.Slow, Selected: m.Selected,
		})
	}
	return d
}

func (l Local) JoinPool(ctx context.Context, invite string, allowPublic bool) (pool.JoinResult, error) {
	desired := ""
	if l.Watch != nil && l.Watch.Config != nil && l.Watch.Config.Worker != nil {
		desired = l.Watch.Config.Worker.Name
	}
	if err := worker.EnsureControl(ctx, l.Paths); err != nil {
		return pool.JoinResult{}, err
	}
	var res pool.JoinResult
	err := worker.Post(ctx, l.Paths, "/join", map[string]any{"invite": invite, "name": desired, "public": allowPublic}, &res)
	return res, err
}

func (l Local) LeavePool(ctx context.Context) error {
	if err := worker.EnsureControl(ctx, l.Paths); err != nil {
		return err
	}
	return worker.Post(ctx, l.Paths, "/leave", nil, nil)
}

func (l Local) CreateInvite(ctx context.Context) (string, string, time.Time, error) {
	if l.Paths.State == "" {
		return "", "", time.Time{}, errors.New("state folder is not configured")
	}
	if _, err := hub.AskStatus(ctx, l.Paths); err != nil {
		if errors.Is(err, transport.ErrNotRunning) {
			return "", "", time.Time{}, errors.New("start the hub before creating an invite")
		}
		return "", "", time.Time{}, err
	}
	ps, err := pool.Open(l.Paths.State)
	if err != nil {
		return "", "", time.Time{}, err
	}
	var reserved []string
	if l.Watch != nil && l.Watch.Config != nil && l.Watch.Config.Hub != nil {
		for _, w := range l.Watch.Config.Hub.Workers {
			reserved = append(reserved, w.Name)
		}
	}
	inv, err := hub.IssueInvite(ctx, l.Paths, ps, reserved, "")
	if err != nil {
		return "", "", time.Time{}, err
	}
	return inv.Token, inv.Address, inv.Expires, nil
}

func (l Local) SelectModel(ctx context.Context, name string) error {
	if err := worker.EnsureControl(ctx, l.Paths); err != nil {
		return err
	}
	return worker.Post(ctx, l.Paths, "/model", map[string]string{"name": name}, nil)
}

func (l Local) SetAvailable(ctx context.Context, available bool) error {
	if err := worker.EnsureControl(ctx, l.Paths); err != nil {
		return err
	}
	if available {
		_, _ = worker.Observe(ctx, l.Paths)
	}
	return worker.Post(ctx, l.Paths, "/available", map[string]any{"available": available, "terminal": false}, nil)
}

func (l Local) PauseWorker(ctx context.Context, paused bool) error {
	path := "/resume"
	if paused {
		path = "/pause"
	}
	return worker.Post(ctx, l.Paths, path, struct{}{}, nil)
}

func (l Local) SetPower(ctx context.Context, settings PowerSettings) error {
	if err := worker.EnsureControl(ctx, l.Paths); err != nil {
		return err
	}
	return worker.Post(ctx, l.Paths, "/power", settings, nil)
}

func (l Local) AnswerQuestion(ctx context.Context, id, choice string) error {
	return worker.Post(ctx, l.Paths, "/power/answer", worker.Answer{ID: id, Choice: choice}, nil)
}
