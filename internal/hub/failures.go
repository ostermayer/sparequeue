package hub

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/text"
)

func (r *jobRun) classifyFailure(ctx context.Context, runErr error) llm.Reason {
	if end := r.claim.Log.State().End; end != nil {
		if end.Repeated {
			return llm.ReasonMachineProblem
		}
		return llm.ReasonLimitReached
	}
	if errors.Is(runErr, llm.ErrStopped) {
		return llm.ReasonStopped
	}
	if errors.Is(runErr, llm.ErrPower) {
		return llm.ReasonPower
	}
	stCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	st, err := r.client.Status(stCtx)
	if err == nil {
		if st.State == llm.Inactive {
			return llm.ReasonStopped
		}
		if st.State == llm.Paused && (st.Reason == llm.ReasonPower || canBePause(runErr)) {
			return llm.ReasonPower
		}
	}
	return failureReason(runErr, st, err == nil)
}

func failureReason(runErr error, st llm.Status, connected bool) llm.Reason {
	if code := llm.ReasonOfError(runErr); code != "" && code != llm.ReasonOther {
		if code == llm.ReasonWorkerLost && connected && st.Reason != "" {
			return st.Reason
		}
		return code
	}
	if !connected {
		return llm.ReasonWorkerLost
	}
	if st.Reason != "" {
		return st.Reason
	}
	if st.State == llm.Problem {
		return llm.ReasonMachineProblem
	}
	return llm.ReasonOther
}

func (r *jobRun) alternatives(job queue.Job) (count int, alt, larger string) {
	allow := func(w, m string) bool { ok, _ := r.h.allowsModel(w, m, r.rt); return ok }
	able := r.board.ableWorkers(r.claim.Wanted, r.claim.PinnedWorker, job.MinContext, allow)
	for _, m := range able {
		if m.Name == r.name {
			continue
		}
		if alt == "" {
			alt = m.Name
		}
		if r.workerCtx > 0 && m.Context > r.workerCtx && larger == "" {
			larger = m.Name
		}
	}
	return len(able), alt, larger
}

func (r *jobRun) buildOutcome(code llm.Reason, runErr error) queue.Outcome {
	job, _ := r.h.Store.Get(r.claim.Name)
	count, alt, larger := r.alternatives(job)
	detail := ""
	if end := r.claim.Log.State().End; end != nil {
		detail = end.Reason
	} else if runErr != nil {
		detail = runErr.Error()
	}
	out := queue.Outcome{
		Worker: r.name, Model: r.model, Code: code, Detail: text.Cut(text.Line(detail), 200),
		Start: r.start, MaxRetries: r.h.Config.Limits.Attempts, EligibleWorkers: count,
		LargerContextAvail: larger != "", WorkerContext: r.workerCtx, PreferWorker: alt,
	}
	r.diagnose(&out, job, larger)
	r.backoff(&out, len(job.Tries))
	return out
}

func (r *jobRun) diagnose(out *queue.Outcome, job queue.Job, largerWorker string) {
	code, claim, name, altWorker := out.Code, r.claim, r.name, out.PreferWorker
	switch code {
	case llm.ReasonLimitReached:
		out.ForceFail = true
		out.Diagnosis = fmt.Sprintf("Job %s reached a limit: %s.", claim.Name, out.Detail)
		out.NextStep = "Check sq show " + claim.Name + " or raise limits before sq retry."
	case llm.ReasonContextFull:
		if largerWorker != "" {
			out.PreferWorker = largerWorker
			out.Diagnosis = fmt.Sprintf("%s ran out of context. The job goes on with %s (larger context).", name, largerWorker)
			out.NextStep = "Wait for " + largerWorker + " to finish."
		} else {
			out.ForceFail = true
			out.Diagnosis = fmt.Sprintf("No connected machine has a larger context than %s for this job.", name)
			out.NextStep = "Connect a worker with a larger context or shorten the brief, then run sq retry."
		}
	case llm.ReasonWorkerLost:
		if altWorker != "" {
			out.Diagnosis = fmt.Sprintf("%s lost its connection. The job goes on with %s.", name, altWorker)
			out.NextStep = "Check " + name + " or wait for " + altWorker + "."
		} else {
			out.Diagnosis = fmt.Sprintf("%s lost its connection. Waiting for %s to return.", name, name)
			out.NextStep = "Check " + name + " and run sq workers."
		}
	default:
		r.diagnoseMachine(out, job)
	}
}

func (r *jobRun) diagnoseMachine(out *queue.Outcome, job queue.Job) {
	name, claim, code, altWorker := r.name, r.claim, out.Code, out.PreferWorker
	sameJobFailedElsewhere := slices.ContainsFunc(job.Tries, func(tr queue.Try) bool {
		return tr.Worker != "" && tr.Worker != name && tr.Code == code
	})
	otherJobsBad := r.board.otherJobsFailedOnMachine(name, claim.Name)
	switch {
	case sameJobFailedElsewhere:
		out.Diagnosis = fmt.Sprintf("This job failed with %s on two machines, so the job itself is likely the cause (for example, too large).", code.Label())
		out.NextStep = "Inspect sq show " + claim.Name + " and adjust the job before sq retry."
	case otherJobsBad:
		out.Diagnosis = fmt.Sprintf("Different jobs failed on %s (%s), so %s is likely the cause.", name, code.Label(), name)
		out.NextStep = "Check " + name + " and run sq workers resume " + name + " once fixed."
	case altWorker != "":
		out.Diagnosis = fmt.Sprintf("%s failed (%s). The job goes on with %s.", name, code.Label(), altWorker)
		out.NextStep = "Wait for " + altWorker + " or check " + name + "."
	default:
		out.Diagnosis = fmt.Sprintf("%s failed (%s).", name, code.Label())
		out.NextStep = "Check " + name + " or run sq show " + claim.Name + "."
	}

}

func (r *jobRun) backoff(out *queue.Outcome, tries int) {
	code, altWorker := out.Code, out.PreferWorker
	// Growing backoff wait when retrying on the same machine or when no fresh machine is available immediately.
	immediateOther := altWorker != "" && slices.Contains([]llm.Reason{
		llm.ReasonWorkerLost, llm.ReasonModelCrashed, llm.ReasonMachineProblem, llm.ReasonSandboxFailed,
	}, code)
	if code == llm.ReasonContextFull && out.LargerContextAvail {
		immediateOther = true
	}
	if !immediateOther && !out.ForceFail {
		base := r.h.Rest
		if base <= 0 {
			base = DefaultRest
		}
		shift := min(tries+1, 4)
		out.RetryWait = base << shift
	}
}
