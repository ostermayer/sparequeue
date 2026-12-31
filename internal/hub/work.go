package hub

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ostermayer/sparequeue/internal/history"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/work"
)

func (h *Hub) workNext(ctx context.Context, name, model string, pinned bool, client *llm.Client, board *board) (worked, progressed, retryable bool, err error) {
	return h.workNextFor(ctx, name, model, pinned, h.workerSlots(name, nil), client, board)
}

func (h *Hub) workNextFor(ctx context.Context, name, model string, pinned bool, slots int, client *llm.Client, board *board) (worked, progressed, retryable bool, err error) {
	st, _, _ := board.snapshot(name)
	return h.workNextWith(ctx, name, model, pinned, st.Context, slots, client, board, nil)
}

type jobRun struct {
	h                *Hub
	board            *board
	rt               *poolRuntime
	name, model      string
	workerCtx, slots int
	client           *llm.Client
	claim            *queue.Claim
	start            time.Time
	outcome          string
}

func (h *Hub) workNextWith(ctx context.Context, name, model string, pinned bool, workerCtx, slots int, client *llm.Client, board *board, rt *poolRuntime) (worked, progressed, retryable bool, err error) {
	claim, err := h.nextClaim(name, model, pinned, workerCtx, board, rt)
	if claim == nil || err != nil {
		return false, false, false, err
	}
	defer claim.Close()
	board.clearClaimable(claim.Name)
	defer board.begin(name, claim.Name, model)()
	run := jobRun{h: h, board: board, rt: rt, name: name, model: model, workerCtx: workerCtx, slots: slots,
		client: client, claim: claim, start: h.now().UTC(), outcome: history.OutcomeInterrupted}
	defer run.acknowledge(ctx)
	fmt.Fprintf(h.Out, "%s works on %s with %s\n", name, claim.Name, model)
	before := claim.Log.State().Steps
	job := run.work()
	err = job.Run(ctx)
	progressed = claim.Log.State().Steps > before
	if end := claim.Log.State().End; err == nil && end != nil && end.Reason == "" {
		return true, true, false, run.complete(ctx)
	}
	retryable, err = run.interrupted(ctx, job.LastRequestBytes, err)
	return true, progressed, retryable, err
}

func (h *Hub) nextClaim(name, model string, pinned bool, workerCtx int, board *board, rt *poolRuntime) (*queue.Claim, error) {
	// Pausing blocks future claims. Existing sessions can finish normally.
	board.claims.RLock()
	defer board.claims.RUnlock()
	if board.paused || board.isQuarantined(name) {
		return nil, nil
	}
	allow := func(w, mod string) bool {
		ok, _ := h.allowsModel(w, mod, rt)
		return ok
	}
	yieldToHigher := func(jobName, wantedModel string, minContext int, exclude []string) bool {
		return board.shouldYield(jobName, name, wantedModel, minContext, exclude, allow, func(w string) int {
			return h.workerSlots(w, rt)
		}, h.OrderHold)
	}
	return h.Store.ClaimNextWith(queue.ClaimOptions{
		Worker: name, Model: model, ModelPinned: pinned, Context: workerCtx, AbleWorkers: h.ableNames(board, rt), YieldToHigher: yieldToHigher,
	})
}

func (r *jobRun) acknowledge(ctx context.Context) {
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_ = r.client.FinishedOutcome(fctx, r.claim.Name, r.outcome)
}

func (r *jobRun) work() work.Work {
	claim := r.claim
	return work.Work{
		Job: claim.Name, Kind: claim.Kind, Brief: claim.Brief, Tree: claim.Tree, Log: claim.Log,
		Client: r.client, Limits: r.h.Config.Limits, PriorSteps: claim.PriorSteps, PriorTokens: claim.PriorTokens,
		PriorFindings: claim.PriorFindings, RetryHint: claim.RetryHint,
	}
}

func (r *jobRun) complete(ctx context.Context) error {
	if _, err := r.claim.SettleOutcome(queue.Outcome{}); err != nil {
		return err
	}
	r.board.recordSuccess(r.name)
	r.outcome = history.OutcomeEnded
	r.h.RunHistoryPrune()
	r.h.checkAlerts(ctx, r.board, r.rt)
	fmt.Fprintf(r.h.Out, "%s ended the job %s\n", r.name, r.claim.Name)
	return nil
}

func (r *jobRun) interrupted(ctx context.Context, requestBytes int, err error) (bool, error) {
	if r.claim.Log.State().End == nil {
		if ctx.Err() != nil {
			return false, r.claim.RecordProgress()
		}
		if errors.Is(err, llm.ErrModelChanged) {
			return true, r.claim.ClearPause()
		}
	}
	code := r.classifyFailure(ctx, err)
	switch {
	case code == llm.ReasonStopped:
		return true, r.claim.Stopped(r.name)
	case code == llm.ReasonPower:
		return true, r.claim.Pause(r.name, r.model, r.slots)
	case errors.Is(err, llm.ErrBusy):
		return true, r.claim.RecordProgress()
	}
	// An unknown or implausible context cannot set a minimum for other machines.
	if code == llm.ReasonContextFull && (r.workerCtx <= 0 || requestBytes > 0 && requestBytes/3 < r.workerCtx/2) {
		code = llm.ReasonMachineProblem
	}
	return false, r.failed(ctx, code, err)
}

func (r *jobRun) failed(ctx context.Context, code llm.Reason, err error) error {
	h, board, name, claim := r.h, r.board, r.name, r.claim
	qNow, qReason := board.recordFailure(name, claim.Name, code)
	if qNow {
		fmt.Fprintf(h.Out, "Machine %s marked problem: %s\n", name, qReason)
		_ = h.Store.ClearPreferWorker(name)
	}
	out := r.buildOutcome(code, err)
	out.MachineQuarantined = board.isQuarantined(name)
	settled, settleErr := claim.SettleOutcome(out)
	if settleErr != nil {
		return settleErr
	}
	if settled.Failed {
		r.outcome = history.OutcomeEnded
		h.RunHistoryPrune()
	}
	h.checkAlerts(ctx, board, r.rt)
	if err != nil {
		return fmt.Errorf("the job %s failed (%s): %s", claim.Name, code.Label(), out.Diagnosis)
	}
	fmt.Fprintf(h.Out, "%s ended the job %s (%s)\n", name, claim.Name, code.Label())
	return nil
}
