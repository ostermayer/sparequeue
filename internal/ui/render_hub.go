package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/watch"
)

func renderHub(state State, p palette, width, height int) []string {
	var top []string
	if state.Err != "" {
		top = append(top, p.accent(text.Fit("! Error: "+state.Err, width)))
	} else if att := state.Snapshot.Attention; att != nil && att.Problem {
		line := "! " + text.Line(att.Summary)
		if att.NextStep != "" {
			line += "  Next: " + text.Line(att.NextStep)
		}
		top = append(top, p.accent(text.Fit(line, width)))
	} else if state.HistoryErr != "" {
		top = append(top, p.accent(text.Fit("! History settings error: "+state.HistoryErr, width)))
	}
	for _, a := range state.UsedAlerts {
		top = append(top, p.accent(text.Fit(fmt.Sprintf("! Someone used an invite: %s from %s", text.Line(a.Name), text.Line(a.Address)), width)))
	}
	if len(state.Pending) > 0 {
		first := state.Pending[0]
		addr := text.Line(first.Address)
		if addr == "" {
			addr = "unknown"
		}
		top = append(top, p.accent(text.Fit(fmt.Sprintf("! %s (%s) wants to join — press v to approve or refuse", text.Line(first.Name), addr), width)))
	}

	g := classifyHubJobs(state.Snapshot)
	totalJobs := len(g.now) + len(g.next) + len(g.done)
	activeGroup, localSel := -1, -1
	if totalJobs > 0 {
		sel := clamp(state.SelectedIdx, 0, totalJobs-1)
		switch {
		case sel < len(g.now):
			activeGroup, localSel = 0, sel
		case sel < len(g.now)+len(g.next):
			activeGroup, localSel = 1, sel-len(g.now)
		default:
			activeGroup, localSel = 2, sel-len(g.now)-len(g.next)
		}
	}

	jobsNeeded := max(len(g.now), 1) + max(len(g.next), 1) + max(len(g.done), 1)
	machines := state.Snapshot.Machines
	if len(machines) == 0 {
		top = append(top, p.dim(text.Fit("Machines  none (run sq invite to add a worker)", width)))
	} else if len(machines) <= 4 && height >= len(top)+1+len(machines)+6+min(jobsNeeded, 9) {
		top = append(top, sectionHeader("Machines", "(w details)", p, width))
		for _, m := range machines {
			top = append(top, renderMachineCompact(m, state.Now, p, width))
		}
	} else {
		top = append(top, renderMachinesSummaryLine(machines, p, width))
	}

	useSpacers := height >= len(top)+3+3+3
	spacerCount := 0
	if useSpacers {
		spacerCount = 3
	}
	availRows := max(height-len(top)-3-spacerCount, 0)
	alloc := allocateGroupRows(availRows, [3]int{len(g.now), len(g.next), len(g.done)}, activeGroup)

	out := top
	appendGroup := func(title string, count, rows int, renderRows func(limit int) []string) {
		if useSpacers {
			out = append(out, "")
		}
		out = append(out, groupHeader(title, max(count-rows, 0), p, width))
		out = append(out, renderRows(rows)...)
	}

	appendGroup("Now", len(g.now), alloc[0], func(limit int) []string {
		if limit == 0 {
			return nil
		}
		if len(g.now) == 0 {
			return []string{indentDim(`No active work. Run sq review "Check ..." or sq ask "..."`, p, width)}
		}
		sel := -1
		if activeGroup == 0 {
			sel = localSel
		}
		start := 0
		if sel >= 0 {
			start = scrollStart(sel, len(g.now), limit)
		}
		var rows []string
		for i := start; i < min(start+limit, len(g.now)); i++ {
			rows = append(rows, renderNowRow(g.now[i], state.Now, i == sel, p, width))
		}
		return rows
	})

	appendGroup("Next", len(g.next), alloc[1], func(limit int) []string {
		if limit == 0 {
			return nil
		}
		if len(g.next) == 0 {
			return []string{indentDim(`Nothing queued. Run sq review "Check ..." or sq ask "..."`, p, width)}
		}
		sel := -1
		if activeGroup == 1 {
			sel = localSel
		}
		start := 0
		if sel >= 0 {
			start = scrollStart(sel, len(g.next), limit)
		}
		var rows []string
		for i := start; i < min(start+limit, len(g.next)); i++ {
			rows = append(rows, renderNextRow(g.next[i].job, machines, i == sel, p, width))
		}
		return rows
	})

	appendGroup("Done", len(g.done), alloc[2], func(limit int) []string {
		if limit == 0 {
			return nil
		}
		if len(g.done) == 0 {
			return []string{indentDim("No finished work yet.", p, width)}
		}
		sel := -1
		if activeGroup == 2 {
			sel = localSel
		}
		start := 0
		if sel >= 0 {
			start = scrollStart(sel, len(g.done), limit)
		}
		var rows []string
		for i := start; i < min(start+limit, len(g.done)); i++ {
			rows = append(rows, renderDoneRow(g.done[i].job, state.HistorySettings, state.Now, i == sel, p, width))
		}
		return rows
	})

	return clampLines(out, height)
}

func allocateGroupRows(total int, counts [3]int, active int) [3]int {
	var alloc [3]int
	if total <= 0 {
		return alloc
	}
	want := [3]int{max(counts[0], 1), max(counts[1], 1), max(counts[2], 1)}
	for i := range 3 {
		if total == 0 {
			break
		}
		alloc[i] = 1
		total--
	}
	start := 0
	if active >= 0 && active < 3 {
		start = active
	}
	for total > 0 {
		progressed := false
		for step := range 3 {
			i := (start + step) % 3
			if total > 0 && alloc[i] < want[i] {
				alloc[i]++
				total--
				progressed = true
			}
		}
		if !progressed {
			break
		}
	}
	return alloc
}

func groupHeader(title string, hidden int, p palette, width int) string {
	if hidden <= 0 {
		return p.bold(text.Fit(title, width))
	}
	return sectionHeader(title, fmt.Sprintf("(+%d more)", hidden), p, width)
}

func sectionHeader(title, suffix string, p palette, width int) string {
	t := text.Fit(title, width)
	rem := width - text.Width(t) - 2
	if rem < 4 {
		return p.bold(t)
	}
	return p.bold(t) + "  " + p.dim(text.Fit(suffix, rem))
}

func indentDim(s string, p palette, width int) string {
	if width <= 3 {
		return p.dim(text.Fit(s, width))
	}
	return "  " + p.dim(text.Fit(s, width-2))
}

func renderMachineCompact(m watch.Machine, now time.Time, p palette, width int) string {
	badge, accent := machineBadge(m.State)
	name := text.Line(m.Name)
	model := orDash(text.Line(m.Model))
	if width < 24 {
		return paintIf(p, accent, text.Fit(name+" "+badge, width))
	}
	if width < 56 {
		stateW := 10
		nameW := width - stateW - 1
		return text.Pad(name, nameW) + " " + paintIf(p, accent, text.Pad(badge, stateW))
	}
	nameW, modelW, stateW := 14, 18, 11
	if width >= 100 {
		nameW, modelW = 18, 24
	}
	line := text.Pad(name, nameW) + " " + p.dim(text.Pad(model, modelW)) + " " + paintIf(p, accent, text.Pad(badge, stateW))
	restW := width - nameW - modelW - stateW - 3
	if len(m.Jobs) > 0 && restW >= 6 {
		line += " " + text.Fit(formatRunning(m.Jobs[0], now), restW)
	}
	return line
}

func renderMachinesSummaryLine(machines []watch.Machine, p palette, width int) string {
	counts := map[string]int{}
	order := []string{"working", "available", "ready", "loading", "starting", "paused", "asleep", "problem", "inactive", "gone"}
	for _, m := range machines {
		st := strings.ToLower(text.Line(string(m.State)))
		if st == "" {
			st = "unknown"
		}
		counts[st]++
	}
	var parts []string
	for _, st := range order {
		if n := counts[st]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, st))
			delete(counts, st)
		}
	}
	for st, n := range counts {
		parts = append(parts, fmt.Sprintf("%d %s", n, st))
	}
	summary := fmt.Sprintf("%d (%s)  w details", len(machines), strings.Join(parts, ", "))
	return sectionHeader("Machines", summary, p, width)
}
