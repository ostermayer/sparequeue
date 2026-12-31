package ui

import (
	"fmt"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/watch"
)

func renderMachinesView(state State, p palette, width, height int) []string {
	all := buildMachinesLines(state, p, width)
	off := clamp(state.Scroll, 0, max(len(all)-height, 0))
	return clampLines(all[off:min(off+height, len(all))], height)
}

func (s *State) maxMachinesScroll() int {
	w, bodyH := s.viewport()
	lines := buildMachinesLines(*s, palette{}, w)
	return max(len(lines)-bodyH, 0)
}

func buildMachinesLines(state State, p palette, width int) []string {
	lines := []string{p.bold(text.Fit("Machines", width))}
	if len(state.Snapshot.Machines) == 0 {
		lines = append(lines, p.dim(text.Fit("No machines configured. Run sq invite to add a worker.", width)))
	} else {
		sel := clamp(state.SelectedMachine, 0, len(state.Snapshot.Machines)-1)
		for i, m := range state.Snapshot.Machines {
			rp := p
			if i == sel {
				rp = palette{}
			}
			rows := renderMachine(m, state.Now, rp, max(width-2, 1))
			for j, row := range rows {
				if j == 0 {
					if i == sel {
						lines = append(lines, p.selected(padClean("> "+row, width)))
						continue
					}
					lines = append(lines, "  "+row)
				} else {
					lines = append(lines, "  "+row)
				}
			}
		}
	}
	lines = append(lines, "", p.bold(text.Fit("Models", width)))
	if len(state.Snapshot.Models) == 0 {
		lines = append(lines, p.dim(text.Fit("No model mark counts yet.", width)))
	} else {
		for _, c := range state.Snapshot.Models {
			lines = append(lines, renderModelCount(c, p, width))
		}
	}
	return lines
}

func renderHistory(state State, p palette, width, height int) []string {
	sum := state.HistorySummary
	settings := state.HistorySettings
	if state.HistoryDirty {
		settings = state.HistoryDraft
	}
	isWorker := state.Snapshot.Role == watch.Worker

	lines := []string{p.bold(text.Fit("History Settings", width))}
	if state.HistoryErr != "" {
		lines = append(lines, p.accent(text.Fit("! History settings error: "+state.HistoryErr, width)))
	}
	lines = append(lines, kvLine("Used", config.FormatBytes(sum.Bytes), width, p, false))
	if isWorker {
		lines = append(lines, kvLine("Entries", fmt.Sprintf("%d local %s", sum.Count, plural(sum.Count, "entry", "entries")), width, p, false))
	} else {
		ended := fmt.Sprintf("%d %s (%d unopened)", sum.Count, plural(sum.Count, "job", "jobs"), sum.Unseen)
		lines = append(lines, kvLine("Ended", ended, width, p, sum.Unseen > 0))
		if sum.OverLimitUnseen > 0 {
			for _, wline := range wrapClean(overLimitUnseenLine(sum.OverLimitUnseen), width) {
				lines = append(lines, p.accent(wline))
			}
		}
	}
	lines = append(lines, "")

	keepVal := config.FormatHistoryKeep(settings.KeepDays)
	limitVal := config.FormatHistoryLimit(settings.LimitBytes)
	if state.HistoryErr != "" && !state.HistoryDirty {
		keepVal = "error"
		limitVal = "error"
	}
	clearDesc := "clear all ended jobs now (asks first)"
	if isWorker {
		clearDesc = "clear local history now (asks first)"
	}
	rows := []struct{ label, value, desc string }{
		{"Keep", keepVal, "1d | 7d | 30d | forever"},
		{"Limit", limitVal, "500 MB | 1 GB | 5 GB | 20 GB | off"},
		{"Clear Now", "", clearDesc},
	}
	sel := clamp(state.SelectedHistory, 0, len(rows)-1)
	for i, r := range rows {
		cursor := "  "
		if i == sel {
			cursor = "> "
		}
		var raw string
		if r.value != "" {
			raw = fmt.Sprintf("%s%-11s %-10s %s", cursor, r.label, r.value, r.desc)
		} else {
			raw = fmt.Sprintf("%s%-11s %s", cursor, r.label, r.desc)
		}
		if i == sel {
			lines = append(lines, p.selected(padClean(raw, width)))
		} else if i == 2 {
			lines = append(lines, p.accent(text.Fit(raw, width)))
		} else {
			lines = append(lines, text.Fit(raw, width))
		}
	}
	if state.HistoryDirty {
		lines = append(lines, p.accent(text.Fit("Unsaved changes: press Enter to save or Esc to cancel.", width)))
	}

	lines = append(lines, "")
	if isWorker {
		lines = append(lines,
			p.dim(text.Fit("Keeps only local job facts, never code, briefs, or results.", width)),
			p.dim(text.Fit("The hub cannot read or clear this computer's history.", width)),
		)
	} else {
		lines = append(lines,
			p.dim(text.Fit("Only ended jobs clear. Waiting, running, and paused jobs stay.", width)),
			p.dim(text.Fit("Model mark counts stay (sq history clear --all resets them).", width)),
		)
	}
	lines = append(lines, p.dim(text.Fit("j/k move  Left/Right change  Enter save  c clear  Esc back", width)))
	return clampLines(lines, height)
}

func overLimitUnseenLine(n int) string {
	return fmt.Sprintf("Over the limit: %d new results are kept until you open them or for 24 hours.", n)
}
