// Package watch collects what runs on this computer. `sq watch --json`, the terminal UI and `list` show it.
package watch

import (
	"context"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/worker"
)

type Role string

const (
	Hub    Role = "hub"
	Worker Role = "worker"
)

// Machine is one computer that runs a model.
type Machine struct {
	Name    string           `json:"name"`
	Model   string           `json:"model"`
	State   llm.MachineState `json:"state"`
	Detail  string           `json:"detail,omitempty"`
	Reason  llm.Reason       `json:"reason,omitempty"`
	Context int              `json:"context,omitempty"`
	Jobs    []Running        `json:"jobs"`
}

// Running is a job that a machine does now.
type Running struct {
	Name   string    `json:"name"`
	Since  time.Time `json:"since"`
	Steps  int       `json:"steps"`
	Tokens int       `json:"tokens"`
	Speed  float64   `json:"speed"` // tokens per second in the last answer
}

// Snapshot is everything at one moment.
type Snapshot struct {
	Local     *worker.Status
	Role      Role
	Running   bool // whether the hub or the worker runs on this computer
	Machines  []Machine
	Jobs      []queue.Job
	Models    []queue.Count
	Attention *Attention `json:"attention,omitempty"`
}

// Source reads the state of this computer.
type Source struct {
	Config *config.Config
	Paths  config.Paths
	Store  *queue.Store // nil on a computer that is only a worker
}

// Snapshot returns the view of the hub, or of the worker if this computer is not a hub.
func (s *Source) Snapshot(ctx context.Context) (Snapshot, error) {
	if s.Store == nil {
		return s.worker(ctx)
	}
	jobs, err := s.Store.List()
	if err != nil {
		return Snapshot{}, err
	}
	machines, err := hub.AskStatus(ctx, s.Paths)
	running := err == nil
	if transport.Unavailable(err) {
		machines = nil
		seen := map[string]bool{}
		if s.Config != nil && s.Config.Hub != nil {
			for _, one := range s.Config.Hub.Workers {
				seen[one.Name] = true
				machines = append(machines, hub.Machine{Name: one.Name, State: llm.Gone})
			}
		}
		if ps, perr := pool.Open(s.Paths.State); perr == nil {
			if enrolled, werr := ps.Workers(); werr == nil {
				for _, w := range enrolled {
					if !seen[w.Name] {
						machines = append(machines, hub.Machine{Name: w.Name, State: llm.Gone})
					}
				}
			}
		}
		if saved, oerr := hub.LoadMachineOrder(s.Paths.State); oerr == nil && len(saved) > 0 && len(machines) > 1 {
			byName := make(map[string]hub.Machine, len(machines))
			known := make([]string, len(machines))
			for i, m := range machines {
				byName[m.Name] = m
				known[i] = m.Name
			}
			ordered := make([]hub.Machine, 0, len(machines))
			for _, name := range hub.OrderNames(known, saved) {
				ordered = append(ordered, byName[name])
			}
			machines = ordered
		}
	} else if err != nil {
		return Snapshot{}, err
	}
	var local *worker.Status
	if s.Config != nil && s.Config.Worker != nil {
		own, err := s.worker(ctx)
		if err != nil {
			return Snapshot{}, err
		}
		local = own.Local
	}
	models, merr := s.Store.ModelCounts(jobs)
	if merr != nil {
		models = queue.CountByModel(jobs)
	}
	withProg := withProgress(machines, jobs)
	return Snapshot{Local: local,
		Role: Hub, Running: running, Machines: withProg,
		Jobs: jobs, Models: models,
		Attention: ComputeAttention(jobs, withProg, s.Paths.State, time.Now()),
	}, nil
}

func (s *Source) worker(ctx context.Context) (Snapshot, error) {
	status, err := worker.AskStatus(ctx, s.Paths)
	running := err == nil
	if transport.Unavailable(err) {
		status = worker.Inactive(ctx, s.Paths, *s.Config.Worker)
	} else if err != nil {
		return Snapshot{}, err
	}
	machine := Machine{Name: status.Name, Model: status.Model, State: status.State, Jobs: []Running{}}
	for _, j := range status.Jobs {
		machine.Jobs = append(machine.Jobs, Running{Name: j.Name, Since: j.Since})
	}
	return Snapshot{
		Local: &status, Role: Worker, Running: running && status.Phase != "inactive", Machines: []Machine{machine}, Jobs: []queue.Job{}, Models: []queue.Count{},
	}, nil
}

func withProgress(machines []hub.Machine, jobs []queue.Job) []Machine {
	result := []Machine{}
	for _, one := range machines {
		machine := Machine{
			Name: one.Name, Model: one.Model, State: one.State,
			Detail: one.Detail, Reason: one.Reason, Context: one.Context, Jobs: []Running{},
		}
		for _, job := range one.Jobs {
			running := Running{Name: job.Name, Since: job.Since}
			if session := newest(jobs, job.Name, one.Name, one.Model); session != nil {
				running.Steps, running.Tokens, running.Speed = session.Steps, session.Tokens, session.Speed
			}
			machine.Jobs = append(machine.Jobs, running)
		}
		result = append(result, machine)
	}
	return result
}

// The active model can resume an older session before its next event arrives.
func newest(jobs []queue.Job, name, worker, model string) *queue.Session {
	var found *queue.Session
	for _, job := range jobs {
		if job.Name != name {
			continue
		}
		for i := range job.Sessions {
			s := &job.Sessions[i]
			if s.Ended || s.Worker != "" && s.Worker != worker || model != "" && s.Model != model {
				continue
			}
			if found == nil || s.Last.After(found.Last) {
				found = s
			}
		}
	}
	return found
}
