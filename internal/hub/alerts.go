package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/worker"
)

const (
	alertsFile           = "hub-alerts.json"
	stalledJobAfter      = 10 * time.Minute
	notifyCoalesceWindow = 10 * time.Minute
	alertCheckInterval   = 30 * time.Second

	// Fixed desktop notification messages: never include job names, paths, worker names, or model output.
	NotifyJobFailed      = "A job failed. Open SpareQueue for details."
	NotifyMachineProblem = "A machine has a problem. Open SpareQueue for details."
	NotifyJobStalled     = "A job has waited more than 10 minutes with no machine. Open SpareQueue for details."
)

// QuarantinedMachine persists a hub-quarantined worker across hub restarts.
type QuarantinedMachine struct {
	Reason llm.Reason `json:"reason"`
	Detail string     `json:"detail"`
	At     time.Time  `json:"at"`
}

// AlertState persists active problem, stalled timers, and notification state in STATE/hub-alerts.json.
type AlertState struct {
	NotifiedFailed    map[string]time.Time          `json:"notified_failed,omitempty"`
	NotifiedMachines  map[string]time.Time          `json:"notified_machines,omitempty"`
	NotifiedStalled   map[string]time.Time          `json:"notified_stalled,omitempty"`
	LastJobNotify     time.Time                     `json:"last_job_notify,omitempty"`
	LastMachineNotify time.Time                     `json:"last_machine_notify,omitempty"`
	LastStalledNotify time.Time                     `json:"last_stalled_notify,omitempty"`
	NoMachineSince    map[string]time.Time          `json:"no_machine_since,omitempty"`
	Quarantined       map[string]QuarantinedMachine `json:"quarantined,omitempty"`
	Updated           time.Time                     `json:"updated,omitempty"`
}

// LoadAlertState reads STATE/hub-alerts.json, returning an empty state when absent.
func LoadAlertState(stateDir string) (AlertState, error) {
	if stateDir == "" {
		return AlertState{}, nil
	}
	data, err := os.ReadFile(filepath.Join(stateDir, alertsFile))
	if errors.Is(err, os.ErrNotExist) {
		return AlertState{}, nil
	}
	if err != nil {
		return AlertState{}, err
	}
	var st AlertState
	if err := json.Unmarshal(data, &st); err != nil {
		return AlertState{}, err
	}
	return st, nil
}

func saveAlertState(stateDir string, st AlertState) error {
	if stateDir == "" {
		return nil
	}
	return files.WriteJSON(filepath.Join(stateDir, alertsFile), st)
}

func (h *Hub) notify(ctx context.Context, msg string) {
	if h.Notify != nil {
		h.Notify(ctx, msg)
		return
	}
	go func() {
		nctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		worker.Notify(nctx, msg)
	}()
}

// restoreAlerts loads STATE/hub-alerts.json on hub start.
// If the file is damaged, rename it aside and log one line instead of silently dropping state.
func (h *Hub) restoreAlerts(b *board) {
	st, err := LoadAlertState(h.Paths.State)
	if err != nil {
		src := filepath.Join(h.Paths.State, alertsFile)
		corrupt := filepath.Join(h.Paths.State, fmt.Sprintf("%s.corrupt-%d", alertsFile, h.now().UTC().UnixNano()))
		if rerr := os.Rename(src, corrupt); rerr == nil {
			if h.Out != nil {
				fmt.Fprintf(h.Out, "Moved damaged hub alerts to %s.\n", filepath.Base(corrupt))
			}
		} else if h.Out != nil {
			fmt.Fprintf(h.Out, "Hub alerts error: %v\n", err)
		}
		return
	}
	st.NoMachineSince = nil // while the hub was off, no job waited for a machine
	b.alertMu.Lock()
	b.alerts = st
	b.alertMu.Unlock()
	for name, q := range st.Quarantined {
		b.applyQuarantine(name, q.Reason, q.Detail, q.At)
	}
}

// Stalled uses the hub's eligibility decision, including the worker's allowed models.
func (st AlertState) Stalled(name string, now time.Time) bool {
	since := st.NoMachineSince[name]
	return !since.IsZero() && now.Sub(since) >= stalledJobAfter
}

func (h *Hub) checkAlerts(ctx context.Context, b *board, rt *poolRuntime) {
	if h.Store == nil {
		return
	}
	start := h.now()
	jobs, err := h.Store.List()
	if err != nil {
		return
	}
	b.dropObsoleteTimers(jobs, start)
	now := h.now().UTC()
	paused := b.isPaused()
	b.alertMu.Lock()
	prev := b.alerts
	next := AlertState{Quarantined: b.quarantinedMap(), Updated: prev.Updated}
	if !paused {
		next.NoMachineSince = h.noMachineTimers(b, rt, jobs, prev, now)
	}
	machines := b.machineAlerts(next.Quarantined, prev, now)
	toSend := next.notifications(prev, jobs, machines, now)
	h.saveAlerts(b, next, now)
	b.alertMu.Unlock()
	for _, msg := range toSend {
		h.notify(ctx, msg)
	}
}

func (h *Hub) noMachineTimers(b *board, rt *poolRuntime, jobs []queue.Job, prev AlertState, now time.Time) map[string]time.Time {
	allow := func(w, m string) bool {
		ok, _ := h.allowsModel(w, m, rt)
		return ok
	}
	timers := map[string]time.Time{}
	for _, j := range jobs {
		if j.Phase != queue.Waiting || len(b.ableWorkers(j.Wanted, j.PinnedWorker, j.MinContext, allow)) > 0 {
			continue
		}
		since := prev.NoMachineSince[j.Name]
		if since.IsZero() {
			since = now
		}
		timers[j.Name] = since
	}
	return timers
}

func (b *board) machineAlerts(quarantined map[string]QuarantinedMachine, prev AlertState, now time.Time) map[string]time.Time {
	machines := map[string]time.Time{}
	for _, m := range b.snapshotMachines() {
		if m.State != llm.Problem {
			continue
		}
		at := quarantined[m.Name].At
		if at.IsZero() {
			at = prev.NotifiedMachines[m.Name]
		}
		if at.IsZero() {
			at = now
		}
		machines[m.Name] = at.UTC()
	}
	return machines
}

func (next *AlertState) notifications(prev AlertState, jobs []queue.Job, machines map[string]time.Time, now time.Time) []string {
	failed, stalled := map[string]time.Time{}, map[string]time.Time{}
	for _, j := range jobs {
		if j.Phase == queue.Failed && !j.Seen {
			failed[j.Name] = j.Ended.UTC()
		}
		if next.Stalled(j.Name, now) {
			stalled[j.Name] = next.NoMachineSince[j.Name]
		}
	}
	var messages []string
	var send bool
	next.NotifiedFailed, next.LastJobNotify, send = updateNotified(prev.NotifiedFailed, failed, prev.LastJobNotify, now)
	if send {
		messages = append(messages, NotifyJobFailed)
	}
	next.NotifiedMachines, next.LastMachineNotify, send = updateNotified(prev.NotifiedMachines, machines, prev.LastMachineNotify, now)
	if send {
		messages = append(messages, NotifyMachineProblem)
	}
	next.NotifiedStalled, next.LastStalledNotify, send = updateNotified(prev.NotifiedStalled, stalled, prev.LastStalledNotify, now)
	if send {
		messages = append(messages, NotifyJobStalled)
	}
	return messages
}

// Keep the live state even on a failed write so retries do not notify twice.
func (h *Hub) saveAlerts(b *board, next AlertState, now time.Time) {
	if !b.alertDirty && alertStateEqual(b.alerts, next) {
		return
	}
	next.Updated = now
	b.alerts = next
	err := saveAlertState(h.Paths.State, next)
	b.alertDirty = err != nil
	if err != nil && h.Out != nil {
		fmt.Fprintf(h.Out, "Hub alerts error: %v\n", err)
	}
}

func updateNotified(prev, cur map[string]time.Time, lastSent, now time.Time) (map[string]time.Time, time.Time, bool) {
	if len(cur) == 0 {
		return nil, lastSent, false
	}
	known := make(map[string]time.Time, len(cur))
	for k, ts := range cur {
		if old, ok := prev[k]; ok && old.Equal(ts) {
			known[k] = ts
		}
	}
	// New ones soon after a notification wait for the next one, so no failure stays silent.
	if len(known) == len(cur) || !lastSent.IsZero() && now.Sub(lastSent) < notifyCoalesceWindow {
		return known, lastSent, false
	}
	return maps.Clone(cur), now, true
}

func alertStateEqual(a, b AlertState) bool {
	return a.LastJobNotify.Equal(b.LastJobNotify) &&
		a.LastMachineNotify.Equal(b.LastMachineNotify) &&
		a.LastStalledNotify.Equal(b.LastStalledNotify) &&
		reflect.DeepEqual(a.NotifiedFailed, b.NotifiedFailed) &&
		reflect.DeepEqual(a.NotifiedMachines, b.NotifiedMachines) &&
		reflect.DeepEqual(a.NotifiedStalled, b.NotifiedStalled) &&
		reflect.DeepEqual(a.NoMachineSince, b.NoMachineSince) &&
		reflect.DeepEqual(a.Quarantined, b.Quarantined)
}
