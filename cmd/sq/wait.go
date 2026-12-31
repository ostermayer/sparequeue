package main

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/transport"
)

// waitForJob waits for name to reach a terminal state, printing status changes on errOut (stderr).
// Standard output stays unchanged for scripts.
func waitForJob(ctx context.Context, paths config.Paths, store *queue.Store, name string, errOut io.Writer) (queue.Job, error) {
	wCtx, cancel := context.WithCancel(ctx)
	var reportedTries int
	var done chan struct{}
	if errOut != nil {
		done = make(chan struct{})
		go func() {
			defer close(done)
			reportedTries = reportWaitStatus(wCtx, paths, store, name, errOut)
		}()
	}
	job, err := store.Wait(ctx, name)
	cancel()
	if done != nil {
		<-done
		emitNewTries(job, reportedTries, errOut)
	}
	return job, err
}

func emitNewTries(job queue.Job, reported int, errOut io.Writer) int {
	for i := reported; i < len(job.Tries); i++ {
		tr := job.Tries[i]
		msg := fmt.Sprintf("Attempt %d (%s on %s): %s", i+1, tr.Code.Label(), tr.Worker, tr.Detail)
		if tr.Detail == "" {
			msg = fmt.Sprintf("Attempt %d (%s on %s).", i+1, tr.Code.Label(), tr.Worker)
		}
		fmt.Fprintln(errOut, text.Line(msg))
	}
	return len(job.Tries)
}

func reportWaitStatus(ctx context.Context, paths config.Paths, store *queue.Store, name string, errOut io.Writer) int {
	last := ""
	reportedTries := 0
	emit := func() {
		job, err := store.Get(name)
		if err != nil {
			return
		}
		reportedTries = emitNewTries(job, reportedTries, errOut)
		if job.Phase != queue.Waiting {
			return
		}
		machines, merr := hub.AskStatus(ctx, paths)
		msg := waitReason(job, machines, merr)
		if msg != "" && msg != last {
			last = msg
			fmt.Fprintln(errOut, text.Line(msg))
		}
	}
	emit()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return reportedTries
		case <-ticker.C:
			emit()
		}
	}
}

func waitReason(job queue.Job, machines []hub.Machine, hubErr error) string {
	if transport.Unavailable(hubErr) {
		return "Waiting: hub is stopped. Run sq start in another terminal."
	}
	if hubErr == nil {
		for _, m := range machines {
			for _, j := range m.Jobs {
				if j.Name == job.Name {
					if m.Model != "" {
						return fmt.Sprintf("Running on %s (%s)...", m.Name, m.Model)
					}
					return fmt.Sprintf("Running on %s...", m.Name)
				}
			}
		}
	}
	if job.RetryStatus != "" {
		return job.RetryStatus
	}
	if hubErr != nil {
		return ""
	}
	if job.PausedBy != "" {
		return fmt.Sprintf("Paused by %s; waiting to resume.", job.PausedBy)
	}
	if job.PinnedWorker != "" {
		for _, m := range machines {
			if m.Name != job.PinnedWorker {
				continue
			}
			switch m.State {
			case llm.Gone, llm.Inactive, llm.Problem, llm.Paused:
				return fmt.Sprintf("Waiting: %s is %s.", m.Name, m.State)
			case llm.Loading, llm.Starting:
				return fmt.Sprintf("Waiting: model is loading on %s.", m.Name)
			case llm.Working:
				return fmt.Sprintf("Waiting: %s is busy.", m.Name)
			default:
				if job.Wanted != "" && m.Model != job.Wanted {
					return fmt.Sprintf("Waiting: %s does not have model %s.", m.Name, job.Wanted)
				}
				if job.MinContext > 0 && (m.Context <= 0 || m.Context <= job.MinContext) {
					return fmt.Sprintf("Waiting: %s does not have enough context.", m.Name)
				}
			}
		}
		return fmt.Sprintf("Waiting for %s...", job.PinnedWorker)
	}
	online, loading, busy, paused, hasModel, hasCtx := 0, "", 0, 0, false, false
	for _, m := range machines {
		if m.State == llm.Gone || m.State == llm.Inactive || m.State == llm.Problem {
			continue
		}
		online++
		if (m.State == llm.Loading || m.State == llm.Starting) && loading == "" {
			loading = m.Name
		}
		if m.State == llm.Working {
			busy++
		}
		if m.State == llm.Paused {
			paused++
		}
		if job.Wanted == "" || m.Model == job.Wanted {
			hasModel = true
		}
		if job.MinContext == 0 || m.Context > job.MinContext {
			hasCtx = true
		}
	}
	switch {
	case online == 0:
		return "Waiting: no machine is online (Ctrl-C leaves it queued)."
	case loading != "":
		return fmt.Sprintf("Waiting: model is loading on %s.", loading)
	case paused == online:
		return "Waiting: all machines are paused."
	case busy == online:
		return "Waiting: all machines are busy."
	case job.Wanted != "" && !hasModel:
		return fmt.Sprintf("Waiting: no online machine has model %s.", job.Wanted)
	case job.MinContext > 0 && !hasCtx:
		return "Waiting: no online machine has enough context."
	default:
		return "Waiting for a free machine..."
	}
}
