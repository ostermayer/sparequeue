package ui

import (
	"context"
	"fmt"
	"strings"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/watch"
)

func (s *State) hasConfirm() bool { return s.ConfirmStop || s.ConfirmAction != "" }

func (s *State) confirmPrompt() string {
	switch s.ConfirmAction {
	case "leave":
		return "Leave this pool and remove local key?  y yes  n no"
	case "inactive":
		return "Stop current job and go inactive?  y yes  n no"
	case "pause":
		return "Pause worker and stop current request?  y yes  n no"
	case "model":
		return "Stop current job and switch model?  y yes  n no"
	case "save_history":
		if s.Snapshot.Role == watch.Worker {
			return fmt.Sprintf("This will clear %d local history %s now. Save?  y yes  N no",
				s.ConfirmPruneCount, plural(s.ConfirmPruneCount, "entry", "entries"))
		}
		return fmt.Sprintf("This will clear %d %s now. Save?  y yes  N no",
			s.ConfirmPruneCount, plural(s.ConfirmPruneCount, "job", "jobs"))
	case "clear_history":
		if s.Snapshot.Role == watch.Worker {
			return fmt.Sprintf("Clear %d local history %s (%s)?  y yes  n no",
				s.HistorySummary.Count, plural(s.HistorySummary.Count, "entry", "entries"), config.FormatBytes(s.HistorySummary.Bytes))
		}
		return fmt.Sprintf("Clear %d %s (%s, %d unopened)?  y yes  n no",
			s.HistorySummary.Count, plural(s.HistorySummary.Count, "job", "jobs"), config.FormatBytes(s.HistorySummary.Bytes), s.HistorySummary.Unseen)
	case "refuse":
		return fmt.Sprintf("Refuse %s?  y yes  N no", text.Line(s.ConfirmTarget))
	default:
		return "Stop this worker?  y yes  n no"
	}
}

func (s *State) workerWorking() bool {
	if strings.EqualFold(s.Details.Phase, string(llm.Working)) || len(s.Details.Jobs) > 0 {
		return true
	}
	return len(s.Snapshot.Machines) > 0 && (s.Snapshot.Machines[0].State == llm.Working || len(s.Snapshot.Machines[0].Jobs) > 0)
}

func (s *State) handleConfirm(ctx context.Context, key Key, source Source) (bool, bool) {
	action, target := s.ConfirmAction, s.ConfirmTarget
	if action == "" && s.ConfirmStop {
		action = "stop"
	}
	switch key {
	case KeyQuit:
		return true, false
	case KeyYes, KeyEnter:
		refs := s.ConfirmHistoryRefs
		if (action == "save_history" || action == "refuse") && key == KeyEnter {
			s.ConfirmStop, s.ConfirmAction, s.ConfirmTarget, s.ConfirmPruneCount, s.ConfirmHistoryRefs = false, "", "", 0, nil
			s.Notice = "Action cancelled."
			return false, false
		}
		s.ConfirmStop, s.ConfirmAction, s.ConfirmTarget, s.ConfirmPruneCount, s.ConfirmHistoryRefs = false, "", "", 0, nil
		ctrl, hasCtrl := source.(Controller)
		switch action {
		case "save_history":
			return false, s.saveHistoryDraft(ctx, source)
		case "refuse":
			return false, s.refusePendingWorker(ctx, target, source)
		case "leave":
			if !hasCtrl {
				s.Notice = "Leaving is not supported here."
				return false, false
			}
			if err := ctrl.LeavePool(ctx); err != nil {
				s.Notice = "Leave failed: " + err.Error()
			} else {
				s.Details.Pool = PoolInfo{}
				s.Notice = "Left the pool."
			}
		case "inactive":
			if !hasCtrl {
				s.Notice = "Availability control is not supported here."
				return false, false
			}
			if err := ctrl.SetAvailable(ctx, false); err != nil {
				s.Notice = "Inactive failed: " + err.Error()
			} else {
				s.Notice = "Worker is inactive."
			}
		case "pause":
			if !hasCtrl {
				s.Notice = "Pause control is not supported here."
				return false, false
			}
			if err := ctrl.PauseWorker(ctx, true); err != nil {
				s.Notice = "Pause failed: " + err.Error()
			} else {
				s.Details.Paused = true
				s.Notice = "Worker paused."
			}
		case "model":
			if !hasCtrl {
				s.Notice = "Model selection is not supported here."
				return false, false
			}
			if err := ctrl.SelectModel(ctx, target); err != nil {
				s.Notice = "Select model failed: " + err.Error()
			} else {
				s.View = ViewMain
				s.Notice = "Selected model " + target + "."
			}
		case "clear_history":
			var n int
			var err error
			if cc, ok := source.(ConfirmedHistoryClearer); ok {
				n, err = cc.ClearHistoryConfirmed(ctx, s.Snapshot.Role, refs)
			} else if hc, ok := source.(HistoryController); ok {
				n, err = hc.ClearHistory(ctx, s.Snapshot.Role)
			} else {
				s.Notice = "Clearing history is not supported here."
				return false, false
			}
			if err != nil {
				s.Notice = "Clear history failed: " + err.Error()
			} else if s.Snapshot.Role == watch.Worker {
				s.Details.WorkerHistory = nil
				s.HistorySummary.Count = 0
				s.HistorySummary.Bytes = 0
				s.Notice = fmt.Sprintf("Cleared %d local history %s.", n, plural(n, "entry", "entries"))
			} else {
				kept := make([]queue.Job, 0, len(s.Snapshot.Jobs))
				for _, j := range s.Snapshot.Jobs {
					if j.Phase == queue.Waiting {
						kept = append(kept, j)
					}
				}
				s.Snapshot.Jobs = kept
				s.HistorySummary.Count = 0
				s.HistorySummary.Unseen = 0
				s.HistorySummary.Bytes = 0
				s.HistorySummary.OverLimitUnseen = 0
				s.Notice = fmt.Sprintf("Cleared %d ended %s. Model counts kept.", n, plural(n, "job", "jobs"))
			}
		default:
			if err := source.StopWorker(ctx); err != nil {
				s.Notice = "Stop failed: " + err.Error()
			} else {
				s.Notice = "Worker stopped."
			}
		}
		return false, true
	case KeyNo, KeyEsc:
		s.ConfirmStop, s.ConfirmAction, s.ConfirmTarget, s.ConfirmPruneCount, s.ConfirmHistoryRefs = false, "", "", 0, nil
		s.Notice = "Action cancelled."
	}
	return false, false
}
