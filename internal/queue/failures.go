package queue

import (
	"cmp"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/text"
)

const (
	maxSavedTries = 32
	maxTryDetail  = 200
)

// Try records one failed attempt of a job with a fixed reason code.
type Try struct {
	Code    llm.Reason `json:"code"`
	Worker  string     `json:"worker,omitempty"`
	Model   string     `json:"model,omitempty"`
	Start   time.Time  `json:"start"`
	End     time.Time  `json:"end"`
	Session int        `json:"session,omitempty"`
	Steps   int        `json:"steps,omitempty"`
	Detail  string     `json:"detail,omitempty"`
}

// ClaimOptions controls which worker, model, and context size are claiming work.
type ClaimOptions struct {
	Worker        string
	Model         string
	ModelPinned   bool
	Context       int
	AbleWorkers   AbleWorkers
	YieldToHigher func(jobName, wantedModel string, minContext int, excludeWorkers []string) bool
}

// RetryOptions configures a manual retry (`sq retry [--on WORKER] [--model MODEL]`).
type RetryOptions struct {
	Worker        string // optional preferred worker (--on)
	Model         string // optional model override (--model)
	ExcludeWorker string // optional worker to avoid ("Try on Another Machine")
}

// Outcome describes how one claim ended and what the hub knows about eligible machines.
type Outcome struct {
	Worker             string
	Model              string
	Code               llm.Reason
	Detail             string
	Start              time.Time
	MaxRetries         int
	EligibleWorkers    int
	LargerContextAvail bool
	WorkerContext      int
	PreferWorker       string
	RetryWait          time.Duration
	Diagnosis          string
	NextStep           string
	ForceFail          bool
	MachineQuarantined bool // skip the same-machine retry when quarantined
}

// Settled reports the result of SettleOutcome.
type Settled struct {
	Failed     bool
	RetryIndex int
	MaxRetries int
}

// RetryHintFor returns the short fixed retry hint sent to the model on a same-machine retry.
func RetryHintFor(code llm.Reason) string {
	switch code {
	case llm.ReasonCutOff:
		return "Your last answer was cut off at the output limit. Give a shorter, focused answer and call finish when done."
	case llm.ReasonWrongFormat:
		return "Your last answer had an invalid format. Use a valid tool call with valid JSON arguments."
	default:
		return ""
	}
}

func reasonPhrase(code llm.Reason) string {
	switch code {
	case llm.ReasonCutOff:
		return "the answer was cut off"
	case llm.ReasonWrongFormat:
		return "the model answer had an invalid format"
	case llm.ReasonNoProgress:
		return "the model made no progress in time"
	case llm.ReasonWorkerLost:
		return "the worker lost its connection"
	case llm.ReasonModelCrashed:
		return "the model crashed"
	case llm.ReasonContextFull:
		return "the context limit was reached"
	case llm.ReasonSandboxFailed:
		return "the worker sandbox failed"
	case llm.ReasonMachineProblem:
		return "the worker had a problem"
	case llm.ReasonLimitReached:
		return "a configured limit was reached"
	default:
		return code.Label()
	}
}

// SettleOutcome saves a completed or failed claim with structured reason, retry policy, and diagnosis.
func (c *Claim) SettleOutcome(o Outcome) (Settled, error) {
	state, err := c.store.progress(c.Name)
	if err != nil {
		return Settled{}, err
	}
	if o.MaxRetries <= 0 {
		o.MaxRetries = config.DefaultLimits.Attempts
	}
	if end := c.Log.State().End; end != nil && !end.Repeated {
		return c.finish(state, o)
	}
	if !o.Code.Valid() {
		o.Code = llm.ReasonOther
	}
	now := c.store.now().UTC()
	state.recordFailure(c, o, now)
	if state.TotalFailures > o.MaxRetries || state.shouldFail(o) {
		return c.store.fail(c.Name, state, o, now)
	}
	state.retry(o, now)
	return Settled{RetryIndex: state.TotalFailures, MaxRetries: o.MaxRetries}, c.store.setProgress(c.Name, state)
}

func (c *Claim) attempt(o Outcome, now time.Time) Try {
	return Try{
		Code: o.Code, Worker: o.Worker, Model: cmp.Or(o.Model, c.Log.State().Model),
		Start: cmp.Or(o.Start, c.Log.State().Started), End: now, Session: c.SessionNumber,
		Steps: max(c.Log.State().Steps-c.steps, 0), Detail: cleanDetail(o.Detail),
	}
}

func (c *Claim) finish(state progress, o Outcome) (Settled, error) {
	end := c.Log.State().End
	if end.Reason == "" {
		return Settled{}, c.store.settleWithTries(c.Name, c.Log.State(), state.Old, state.Tries, "", "")
	}
	o.Code, o.Detail = llm.ReasonLimitReached, end.Reason
	state.Tries = appendTry(state.Tries, c.attempt(o, c.store.now().UTC()))
	diag := cmp.Or(o.Diagnosis, end.Reason)
	next := cmp.Or(o.NextStep, "Check sq show "+c.Name+" or raise limits before sq retry.")
	return Settled{Failed: true, MaxRetries: o.MaxRetries}, c.store.settleWithTries(c.Name, c.Log.State(), state.Old, state.Tries, diag, next)
}

func (state *progress) recordFailure(c *Claim, o Outcome, now time.Time) {
	state.PausedModel, state.PausedBy, state.PausedAt = "", "", time.Time{}
	state.Tries = appendTry(state.Tries, c.attempt(o, now))
	totalSteps := c.PriorSteps + c.Log.State().Steps
	if totalSteps > state.ProgressSteps {
		state.Attempts = 0
		state.ProgressSteps = totalSteps
	}
	state.Attempts++
	state.TotalFailures++
	if o.Worker != "" {
		if state.FailedBy == nil {
			state.FailedBy = map[string]int{}
		}
		state.FailedBy[o.Worker]++
	}
}

func (state progress) shouldFail(o Outcome) bool {
	if !o.ForceFail || o.MachineQuarantined {
		return false
	}
	if o.Code == llm.ReasonContextFull {
		return o.WorkerContext > 0 && !o.LargerContextAvail
	}
	return o.EligibleWorkers < 2 || o.Worker == "" || len(state.FailedBy) >= 2
}

func (s *Store) fail(name string, state progress, o Outcome, now time.Time) (Settled, error) {
	state.Phase, state.Ended = Failed, now
	state.Diagnosis = cmp.Or(o.Diagnosis, reasonPhrase(o.Code))
	state.NextStep = cmp.Or(o.NextStep, "Check sq show "+name+" and run sq retry.")
	if state.TotalFailures > o.MaxRetries {
		state.Diagnosis = "The job reached its retry limit."
		if len(state.FailedBy) == 1 {
			for worker := range state.FailedBy {
				state.Diagnosis = fmt.Sprintf("The job reached its retry limit. Only %s tried it.", worker)
			}
		}
		state.NextStep = "Check sq show " + name + " and run sq retry."
	}
	state.Reason = state.Diagnosis
	state.clearPreference()
	state.NextRetryAt = time.Time{}
	_ = os.Remove(s.path(name, "seen"))
	state.EndedBytes = s.dirBytes(s.path(name))
	return Settled{Failed: true, MaxRetries: o.MaxRetries}, s.setProgress(name, state)
}

func (state *progress) retry(o Outcome, now time.Time) {
	// Leave the last retry for a second worker if one becomes available.
	retrySame := state.SameMachineTry == 0 && o.Worker != "" && !o.MachineQuarantined && state.TotalFailures < o.MaxRetries
	state.clearPreference()
	switch o.Code {
	case llm.ReasonCutOff, llm.ReasonWrongFormat, llm.ReasonNoProgress:
		if retrySame {
			state.SameMachineTry = 1
			state.PreferWorker = o.Worker
			state.RetryHint = RetryHintFor(o.Code)
		}
	case llm.ReasonContextFull:
		state.MinContext = max(state.MinContext, o.WorkerContext)
	}
	if state.PreferWorker == "" {
		state.ExcludeWorkers = addUnique(state.ExcludeWorkers, o.Worker)
	}
	state.NextRetryAt = time.Time{}
	if !o.MachineQuarantined && o.RetryWait > 0 {
		state.NextRetryAt = now.Add(o.RetryWait)
	}
	state.Diagnosis, state.NextStep = o.Diagnosis, o.NextStep
	target := cmp.Or(state.PinnedWorker, state.PreferWorker, o.PreferWorker)
	if target != "" {
		state.RetryStatus = fmt.Sprintf("Trying again on %s (%d of %d): %s.", target, state.TotalFailures, o.MaxRetries, reasonPhrase(o.Code))
	} else {
		state.RetryStatus = fmt.Sprintf("Waiting to try again (%d of %d): %s.", state.TotalFailures, o.MaxRetries, reasonPhrase(o.Code))
	}
}

func appendTry(tries []Try, one Try) []Try {
	tries = append(tries, one)
	if len(tries) > maxSavedTries {
		tries = tries[len(tries)-maxSavedTries:]
	}
	return tries
}

func cleanDetail(detail string) string {
	return text.Cut(text.Line(detail), maxTryDetail)
}

func addUnique(list []string, item string) []string {
	if item == "" || slices.Contains(list, item) {
		return list
	}
	return append(list, item)
}
