package ui

import (
	"cmp"
	"context"
	"slices"

	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/watch"
)

type hubJobItem struct {
	job     queue.Job
	running bool
	worker  string
	model   string
	run     watch.Running
}

type hubGroups struct {
	now  []hubJobItem
	next []hubJobItem
	done []hubJobItem
}

type runningEntry struct {
	worker string
	model  string
	run    watch.Running
}

func classifyHubJobs(snap watch.Snapshot) hubGroups {
	runMap := make(map[string]runningEntry, len(snap.Machines))
	for _, m := range snap.Machines {
		for _, r := range m.Jobs {
			if _, exists := runMap[r.Name]; !exists {
				runMap[r.Name] = runningEntry{worker: m.Name, model: m.Model, run: r}
			}
		}
	}

	var runningNow, pausedNow, next, done []hubJobItem
	for _, job := range snap.Jobs {
		if job.Phase != queue.Waiting {
			done = append(done, hubJobItem{job: job})
			continue
		}
		if r, ok := runMap[job.Name]; ok {
			runningNow = append(runningNow, hubJobItem{
				job:     job,
				running: true,
				worker:  r.worker,
				model:   r.model,
				run:     r.run,
			})
			continue
		}
		if job.PausedBy != "" {
			pausedNow = append(pausedNow, hubJobItem{job: job})
			continue
		}
		next = append(next, hubJobItem{job: job})
	}
	slices.SortStableFunc(done, func(a, b hubJobItem) int {
		return cmp.Or(b.job.Ended.Compare(a.job.Ended), cmp.Compare(a.job.Name, b.job.Name))
	})
	return hubGroups{
		now:  append(runningNow, pausedNow...),
		next: next,
		done: done,
	}
}

func hubOrderedJobs(snap watch.Snapshot) []queue.Job {
	g := classifyHubJobs(snap)
	out := make([]queue.Job, 0, len(g.now)+len(g.next)+len(g.done))
	for _, item := range g.now {
		out = append(out, item.job)
	}
	for _, item := range g.next {
		out = append(out, item.job)
	}
	for _, item := range g.done {
		out = append(out, item.job)
	}
	return out
}

func (s *State) markJobSeenLocal(name string) {
	for i := range s.Snapshot.Jobs {
		if s.Snapshot.Jobs[i].Name == name {
			if !s.Snapshot.Jobs[i].Seen && s.HistorySummary.Unseen > 0 {
				s.HistorySummary.Unseen--
			}
			s.Snapshot.Jobs[i].Seen = true
			return
		}
	}
}

func (s *State) openHubInvite(ctx context.Context, source Source) bool {
	ctrl, ok := source.(Controller)
	if !ok {
		s.Notice = "Invites are not supported here."
		return false
	}
	token, addr, exp, err := ctrl.CreateInvite(ctx)
	if err != nil {
		s.Notice = "Invite failed: " + err.Error()
		return false
	}
	s.CreatedInvite = token
	s.InviteListen = addr
	s.InviteExpires = exp
	s.View = ViewInvite
	s.Notice = ""
	return false
}

func (s *State) handleMachines(ctx context.Context, key Key, source Source) (bool, bool) {
	maxOff := s.maxMachinesScroll()
	n := len(s.Snapshot.Machines)
	switch key {
	case KeyEsc:
		s.View = ViewMain
		s.Scroll = 0
		s.Notice = ""
	case KeyUp:
		if n > 0 && s.SelectedMachine > 0 {
			s.SelectedMachine--
			s.Scroll = min(s.Scroll, s.SelectedMachine)
		} else {
			s.Scroll = clamp(s.Scroll-1, 0, maxOff)
		}
	case KeyDown:
		if n > 0 && s.SelectedMachine < n-1 {
			s.SelectedMachine++
		} else {
			s.Scroll = clamp(s.Scroll+1, 0, maxOff)
		}
	case KeyPageUp:
		s.Scroll = clamp(s.Scroll-8, 0, maxOff)
	case KeyPageDown:
		s.Scroll = clamp(s.Scroll+8, 0, maxOff)
	case KeySetup:
		return false, s.moveSelectedMachine(ctx, source, -1)
	case KeyAlways:
		return false, s.moveSelectedMachine(ctx, source, 1)
	}
	return false, false
}

func (s *State) moveSelectedMachine(ctx context.Context, source Source, delta int) bool {
	machines := s.Snapshot.Machines
	if len(machines) < 2 {
		return false
	}
	idx := clamp(s.SelectedMachine, 0, len(machines)-1)
	target := idx + delta
	if target < 0 || target >= len(machines) {
		return false
	}
	mc, ok := source.(MachineOrderController)
	if !ok {
		s.Notice = "Reordering machines is not supported here."
		return false
	}
	known := make([]string, len(machines))
	for i, m := range machines {
		known[i] = m.Name
	}
	name := machines[idx].Name
	if _, err := mc.MoveMachine(ctx, known, name, delta); err != nil {
		s.Notice = "Reorder failed: " + err.Error()
		return false
	}
	machines[idx], machines[target] = machines[target], machines[idx]
	s.SelectedMachine = target
	if delta < 0 {
		s.Notice = "Moved " + name + " up."
	} else {
		s.Notice = "Moved " + name + " down."
	}
	return true
}
