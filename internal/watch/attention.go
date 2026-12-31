package watch

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
)

// Attention summarizes problems on the hub that require a person's attention.
type Attention struct {
	Problem         bool     `json:"problem"`
	Summary         string   `json:"summary"`
	NextStep        string   `json:"next_step,omitempty"`
	UnseenFailed    int      `json:"unseen_failed,omitempty"`
	ProblemMachines []string `json:"problem_machines,omitempty"`
	StalledJobs     []string `json:"stalled_jobs,omitempty"`
}

// ComputeAttention derives persistent hub problem state from jobs, machines, and saved alerts.
// Opening all failed jobs clears UnseenFailed and ends the Problem state when no other issues remain.
func ComputeAttention(jobs []queue.Job, machines []Machine, stateDir string, now time.Time) *Attention {
	if now.IsZero() {
		now = time.Now()
	}
	alerts, _ := hub.LoadAlertState(stateDir)
	att := &Attention{Problem: true, ProblemMachines: problemMachines(machines, alerts)}
	var lastFailed queue.Job
	for _, j := range jobs {
		if j.Phase == queue.Failed && !j.Seen {
			att.UnseenFailed++
			lastFailed = j
		}
		if j.Phase == queue.Waiting && alerts.Stalled(j.Name, now) {
			att.StalledJobs = append(att.StalledJobs, j.Name)
		}
	}
	if att.UnseenFailed == 0 && len(att.ProblemMachines) == 0 && len(att.StalledJobs) == 0 {
		return nil
	}
	att.summarize(lastFailed)
	return att
}

func problemMachines(machines []Machine, alerts hub.AlertState) []string {
	var names []string
	seen := map[string]bool{}
	for _, m := range machines {
		if m.State == llm.Problem {
			names = append(names, m.Name)
			seen[m.Name] = true
		}
	}
	// Map iteration must not trigger a status change between identical polls.
	for _, name := range slices.Sorted(maps.Keys(alerts.Quarantined)) {
		if !seen[name] {
			names = append(names, name)
		}
	}
	return names
}

func (att *Attention) summarize(lastFailed queue.Job) {
	switch {
	case att.UnseenFailed > 0:
		if att.UnseenFailed == 1 {
			att.Summary = fmt.Sprintf("Job %s failed.", lastFailed.Name)
			if lastFailed.Diagnosis != "" {
				att.Summary = lastFailed.Diagnosis
			}
			att.NextStep = lastFailed.NextStep
			if att.NextStep == "" {
				att.NextStep = "Run sq show " + lastFailed.Name + " or open Details."
			}
		} else {
			att.Summary = fmt.Sprintf("%d jobs failed.", att.UnseenFailed)
			att.NextStep = "Run sq list or open Details to inspect failed jobs."
		}
	case len(att.ProblemMachines) > 0:
		att.Summary = fmt.Sprintf("Machine problem: %s.", strings.Join(att.ProblemMachines, ", "))
		att.NextStep = "Check the machine and run sq workers resume " + att.ProblemMachines[0] + "."
	default:
		att.Summary = fmt.Sprintf("%d job(s) waiting more than 10m with no available machine.", len(att.StalledJobs))
		att.NextStep = "Start or connect a worker, or run sq workers."
	}
}
