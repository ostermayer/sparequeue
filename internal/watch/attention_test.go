package watch

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
)

func TestAttentionStatusAppearsAndClears(t *testing.T) {
	plain := Snapshot{Role: Hub, Running: true}
	problem := plain
	problem.Attention = &Attention{Problem: true, Summary: "Failed", UnseenFailed: 1}
	check := func(from, to Snapshot, initial bool) {
		t.Helper()
		lines := changes(from, to, initial)
		if len(lines) != 1 || lines[0].Type != "status" {
			t.Errorf("status change missing: %v", types(lines))
			return
		}
		data, err := json.Marshal(lines[0])
		var got Snapshot
		if err != nil || json.Unmarshal(data, &got) != nil || (got.Attention == nil) != (to.Attention == nil) {
			t.Errorf("wrong attention on status %s: %v", data, err)
		} else if got.Attention != nil && got.Attention.UnseenFailed != 1 {
			t.Errorf("missing failure: %s", data)
		}
	}
	check(Snapshot{}, problem, true)
	check(plain, problem, false)
	check(problem, plain, false)
	if len(changes(problem, problem, false)) != 0 {
		t.Error("unchanged attention emitted another status")
	}
}

func TestStalledAttentionUsesHubModelAllowance(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	jobs := []queue.Job{{Name: "job", Phase: queue.Waiting, Wanted: "x"}}
	machines := []Machine{{Name: "worker", State: llm.Available, Model: "x"}}
	// Only the hub knows that this worker may offer y, but not x.
	state := hub.AlertState{NoMachineSince: map[string]time.Time{"job": now.Add(-10 * time.Minute)}}
	path := filepath.Join(dir, "hub-alerts.json")
	if err := files.WriteJSON(path, state); err != nil {
		t.Fatal(err)
	}
	got := ComputeAttention(jobs, machines, dir, now)
	if got == nil || !slices.Equal(got.StalledJobs, []string{"job"}) {
		t.Fatalf("missed hub stall: %+v", got)
	}
	if err := files.WriteJSON(path, hub.AlertState{}); err != nil {
		t.Fatal(err)
	}
	if got := ComputeAttention(jobs, machines, dir, now); got != nil {
		t.Fatalf("stall still active: %+v", got)
	}
}

func TestSavedMachineAttentionStable(t *testing.T) {
	dir := t.TempDir()
	state := hub.AlertState{Quarantined: map[string]hub.QuarantinedMachine{}}
	for _, worker := range []string{"d", "c", "b", "a"} {
		state.Quarantined[worker] = hub.QuarantinedMachine{Reason: llm.ReasonMachineProblem}
	}
	if err := files.WriteJSON(filepath.Join(dir, "hub-alerts.json"), state); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	got := ComputeAttention(nil, nil, dir, now)
	if got == nil || !slices.Equal(got.ProblemMachines, []string{"a", "b", "c", "d"}) {
		t.Fatalf("unstable machine order can emit a new status on each poll: %+v", got)
	}
}
