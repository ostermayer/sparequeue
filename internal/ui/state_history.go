package ui

import (
	"context"
	"slices"

	"github.com/ostermayer/sparequeue/internal/config"
)

func (s *State) openHistory(ctx context.Context, source Source) bool {
	s.View = ViewHistory
	s.SelectedHistory = 0
	s.Notice = ""
	s.refreshHistorySummary(ctx, source)
	s.HistoryDraft = s.HistorySettings
	s.HistoryDirty = false
	return false
}

func (s *State) refreshHistorySummary(ctx context.Context, source Source) {
	if hc, ok := source.(HistoryController); ok {
		sum, err := hc.HistorySummary(ctx, s.Snapshot.Role)
		if err != nil {
			s.HistoryErr = err.Error()
			return
		}
		s.HistoryErr = ""
		s.HistorySummary = sum
		s.HistorySettings = sum.Settings
	}
}

func (s *State) handleHistory(ctx context.Context, key Key, source Source) (bool, bool) {
	if key == KeyEsc {
		s.HistoryDraft = s.HistorySettings
		s.HistoryDirty = false
		s.View = ViewMain
		s.Notice = ""
		return false, false
	}
	switch key {
	case KeyUp:
		s.SelectedHistory = clamp(s.SelectedHistory-1, 0, 2)
	case KeyDown:
		s.SelectedHistory = clamp(s.SelectedHistory+1, 0, 2)
	case KeyContinue:
		s.promptClearHistory(ctx, source)
	case KeyRight, KeyLeft:
		if s.SelectedHistory == 2 {
			return false, false
		}
		base := s.HistorySettings
		if s.HistoryDirty {
			base = s.HistoryDraft
		}
		step := 1
		if key == KeyLeft {
			step = -1
		}
		s.HistoryDraft = stepHistorySetting(base, s.SelectedHistory, step)
		s.HistoryDirty = historySettingsDiffer(s.HistoryDraft, s.HistorySettings) || s.HistoryErr != ""
		if s.HistoryDirty {
			s.Notice = "Press Enter to save, or Esc to cancel."
		} else {
			s.Notice = ""
		}
	case KeyEnter:
		if s.SelectedHistory == 2 {
			s.promptClearHistory(ctx, source)
			return false, false
		}
		if !s.HistoryDirty && s.HistoryErr == "" {
			s.Notice = "No changes to save."
			return false, false
		}
		if pc, ok := source.(HistoryPruneCounter); ok {
			n, err := pc.WouldPruneHistory(ctx, s.Snapshot.Role, s.HistoryDraft)
			if err != nil {
				s.Notice = "History check failed: " + err.Error()
				return false, false
			}
			if n > 0 {
				s.ConfirmAction = "save_history"
				s.ConfirmPruneCount = n
				s.Notice = ""
				return false, false
			}
		}
		return false, s.saveHistoryDraft(ctx, source)
	}
	return false, false
}

func (s *State) promptClearHistory(ctx context.Context, source Source) {
	s.refreshHistorySummary(ctx, source)
	if s.HistoryErr != "" {
		s.ConfirmHistoryRefs = nil
		s.Notice = "Cannot clear history: " + s.HistoryErr
		return
	}
	s.ConfirmHistoryRefs = slices.Clone(s.HistorySummary.Confirmed)
	s.ConfirmAction = "clear_history"
	s.Notice = ""
}

func (s *State) saveHistoryDraft(ctx context.Context, source Source) bool {
	if hc, ok := source.(HistoryController); ok {
		if err := hc.SaveHistorySettings(ctx, s.HistoryDraft); err != nil {
			s.Notice = "History update failed: " + err.Error()
			return false
		}
	}
	s.HistorySettings = s.HistoryDraft
	s.HistorySummary.Settings = s.HistoryDraft
	s.HistoryDirty = false
	s.HistoryErr = ""
	s.refreshHistorySummary(ctx, source)
	s.Notice = "History settings saved."
	return true
}

func historySettingsDiffer(a, b config.History) bool {
	return a.EffectiveKeepDays() != b.EffectiveKeepDays() || a.EffectiveLimitBytes() != b.EffectiveLimitBytes()
}

var (
	historyKeepChoices  = []int{1, 7, 30, config.HistoryForever}
	historyLimitChoices = []int64{500_000_000, 1_000_000_000, 5_000_000_000, 20_000_000_000, config.HistoryLimitOff}
)

func stepHistorySetting(cur config.History, row, delta int) config.History {
	switch row {
	case 0:
		eff := cur.EffectiveKeepDays()
		idx := -1
		for i, v := range historyKeepChoices {
			if v == eff {
				idx = i
				break
			}
		}
		if idx < 0 {
			idx = nearestKeepIndex(eff, delta)
			cur.KeepDays = historyKeepChoices[idx]
		} else {
			cur.KeepDays = historyKeepChoices[(idx+delta+len(historyKeepChoices))%len(historyKeepChoices)]
		}
	case 1:
		eff := cur.EffectiveLimitBytes()
		idx := -1
		for i, v := range historyLimitChoices {
			if v == eff {
				idx = i
				break
			}
		}
		if idx < 0 {
			idx = nearestLimitIndex(eff, delta)
			cur.LimitBytes = historyLimitChoices[idx]
		} else {
			cur.LimitBytes = historyLimitChoices[(idx+delta+len(historyLimitChoices))%len(historyLimitChoices)]
		}
	}
	return cur
}

func nearestKeepIndex(val, delta int) int {
	for i, v := range historyKeepChoices {
		if v < 0 || val < v {
			if delta < 0 {
				return max(i-1, 0)
			}
			return i
		}
	}
	return len(historyKeepChoices) - 1
}

func nearestLimitIndex(val int64, delta int) int {
	for i, v := range historyLimitChoices {
		if v < 0 || val < v {
			if delta < 0 {
				return max(i-1, 0)
			}
			return i
		}
	}
	return len(historyLimitChoices) - 1
}
