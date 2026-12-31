package ui

import (
	"fmt"
	"time"

	"github.com/ostermayer/sparequeue/internal/history"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/setup"
	"github.com/ostermayer/sparequeue/internal/text"
)

func renderWorker(state State, p palette, width, height int) []string {
	var top []string
	if state.Err != "" {
		top = append(top, p.accent(text.Fit("! Error: "+state.Err, width)))
	} else if state.HistoryErr != "" {
		top = append(top, p.accent(text.Fit("! History settings error: "+state.HistoryErr, width)))
	}
	d := state.Details
	if d.Pool.Pending != nil && !d.Pool.Joined {
		top = append(top,
			p.accent(text.Fit("! Type this code on your hub: "+pool.FormatJoinCode(d.Pool.Pending.Code), width)),
			indentAccent("If your hub doesn't show this computer, stop: the invite came from another hub.", p, width),
		)
	}
	q := activeQuestion(d.Power.Question, state.Now)
	if d.Setup != nil && d.Setup.Active {
		top = append(top, p.accent(text.Fit("! Setup: "+setup.FormatProgress(*d.Setup), width)))
		if q == nil {
			top = append(top, indentAccent("c cancel setup", p, width))
		}
	} else if d.Setup != nil && d.Setup.Error != "" {
		top = append(top, p.accent(text.Fit("! Setup: "+d.Setup.Error, width)))
	}
	if q != nil {
		rem := max(int(time.Until(q.Deadline).Seconds()), 0)
		if !state.Now.IsZero() && !q.Deadline.IsZero() {
			rem = max(int(q.Deadline.Sub(state.Now).Seconds()), 0)
		}
		top = append(top,
			p.accent(text.Fit(fmt.Sprintf("! %s (%ds)", text.Line(q.Prompt), rem), width)),
			indentAccent("c continue  p pause  d always-continue  x always-pause", p, width),
		)
	}

	nowLines := []string{p.bold(text.Fit("Now", width))}
	modelName := ""
	var jobRows []string
	if len(state.Snapshot.Machines) == 0 {
		nowLines = append(nowLines, indentDim("No worker status available.", p, width))
	} else {
		m := state.Snapshot.Machines[0]
		modelName = text.Line(m.Model)
		st := m.State
		if d.Phase != "" {
			st = llm.MachineState(d.Phase)
		}
		label, useAccent := workerStateLabel(st, d.StateDetail)
		info := joinNonEmpty([]string{label, text.Line(m.Name), orDash(modelName)}, "  ")
		nowLines = append(nowLines, indentPaint(info, useAccent, p, width))
		jobs := d.Jobs
		if len(jobs) == 0 {
			jobs = m.Jobs
		}
		for _, job := range jobs {
			row := "* " + formatRunning(job, state.Now)
			if modelName != "" {
				row = fmt.Sprintf("* %s  %s  %s", text.Line(job.Name), modelName, shortDuration(state.Now, job.Since))
			}
			jobRows = append(jobRows, indentAccent(row, p, width))
		}
	}
	// Reserve rows for Next (2) and Done (2) so many active jobs never clip them away.
	if len(jobRows) > 0 {
		reserved := len(top) + len(nowLines) + 4
		if !state.Snapshot.Running {
			reserved++
		}
		if len(d.Missing) > 0 {
			reserved++
		}
		maxJobs := max(height-reserved, 1)
		if len(jobRows) > maxJobs {
			nowLines[0] = groupHeader("Now", len(jobRows)-maxJobs, p, width)
			jobRows = jobRows[:maxJobs]
		}
		nowLines = append(nowLines, jobRows...)
	}
	if !state.Snapshot.Running {
		nowLines = append(nowLines, indentDim("Worker is stopped. Press a or run sq start.", p, width))
	}
	if len(d.Missing) > 0 {
		nowLines = append(nowLines, indentAccent("Next Step: ! "+text.Line(d.Missing[0]), p, width))
	}

	nextLines := []string{
		p.bold(text.Fit("Next", width)),
		indentDim("The hub decides", p, width),
	}

	var statusLines []string
	if d.Pool.Joined {
		shortFP := d.Pool.HubFingerprint
		if len(shortFP) > 16 {
			shortFP = shortFP[:16]
		}
		poolInfo := fmt.Sprintf("%s (%s) as %s", text.Line(d.Pool.HubAddress), shortFP, orDash(text.Line(d.Pool.WorkerName)))
		statusLines = append(statusLines, kvLine("Pool", poolInfo, width, p, false))
	} else if d.Pool.Pending != nil {
		poolInfo := fmt.Sprintf("waiting for approval at %s as %s", text.Line(d.Pool.Pending.HubAddress), orDash(text.Line(d.Pool.Pending.WorkerName)))
		statusLines = append(statusLines, kvLine("Pool", poolInfo, width, p, true))
	} else {
		statusLines = append(statusLines, kvLine("Pool", "not joined (press i or run sq join)", width, p, false))
	}
	ps := d.Power.Settings
	if ps.OnBattery == "" {
		ps = DefaultPowerSettings()
	}
	powerVal := fmt.Sprintf("%s  battery=%s power=%s min=%d%% ask=%ds",
		formatPowerSource(d.Power), ps.OnBattery, ps.OnPower, ps.MinBattery, ps.AskSeconds)
	statusLines = append(statusLines, kvLine("Power", powerVal, width, p, d.Power.OnBattery))

	baseNeed := len(top) + len(nowLines) + len(nextLines) + 2 + len(statusLines)
	useSpacers := height >= baseNeed+3
	if height < baseNeed {
		statusLines = nil
	}
	spacerLines := 0
	if useSpacers {
		spacerLines = 3
		if len(top) > 0 {
			spacerLines++
		}
		if len(statusLines) == 0 {
			spacerLines--
		}
	}

	availDone := max(height-len(top)-len(nowLines)-len(nextLines)-len(statusLines)-1-spacerLines, 0)
	var out []string
	if len(top) > 0 {
		out = append(out, top...)
		if useSpacers {
			out = append(out, "")
		}
	}
	out = append(out, nowLines...)
	if useSpacers {
		out = append(out, "")
	}
	out = append(out, nextLines...)
	if useSpacers {
		out = append(out, "")
	}
	out = append(out, groupHeader("Done", max(len(d.WorkerHistory)-availDone, 0), p, width))
	if availDone > 0 {
		if len(d.WorkerHistory) == 0 {
			out = append(out, indentDim("No local history yet.", p, width))
		} else {
			off := clamp(state.Scroll, 0, max(len(d.WorkerHistory)-availDone, 0))
			for i := off; i < min(off+availDone, len(d.WorkerHistory)); i++ {
				out = append(out, renderWorkerHistoryRow(d.WorkerHistory[i], state.Now, p, width))
			}
		}
	}
	if len(statusLines) > 0 {
		if useSpacers {
			out = append(out, "")
		}
		out = append(out, statusLines...)
	}
	return clampLines(out, height)
}

func renderWorkerHistoryRow(item history.WorkerJob, now time.Time, p palette, width int) string {
	name := text.Line(item.Name)
	kind := text.Line(item.Kind)
	model := orDash(text.Line(item.Model))
	ts := item.Ended
	if ts.IsZero() {
		ts = item.Started
	}
	age := formatAge(now, ts)
	dur := formatDurationMS(item.DurationMS)
	outcome := text.Line(item.Outcome)
	if outcome == "" {
		outcome = history.OutcomeEnded
	}
	accent := outcome != history.OutcomeEnded
	if width < 56 {
		raw := joinNonEmpty([]string{name, model, age, dur, outcome}, " ")
		return indentPaint(raw, accent, p, width)
	}
	nameW, kindW, modelW := 18, 7, 15
	if width >= 100 {
		nameW, modelW = 24, 20
	}
	meta := joinNonEmpty([]string{age, dur, outcome}, "  ")
	restW := max(width-2-nameW-1-kindW-1-modelW-1, 6)
	return "  " + text.Pad(name, nameW) + " " + p.dim(text.Pad(kind, kindW)) + " " +
		p.dim(text.Pad(model, modelW)) + " " + paintIf(p, accent, text.Fit(meta, restW))
}

func indentAccent(s string, p palette, width int) string {
	return indentPaint(s, true, p, width)
}

func indentPaint(s string, accent bool, p palette, width int) string {
	if width <= 3 {
		return paintIf(p, accent, text.Fit(s, width))
	}
	return "  " + paintIf(p, accent, text.Fit(s, width-2))
}

func workerStateLabel(state llm.MachineState, detail string) (string, bool) {
	badge, accent := machineBadge(state)
	if detail != "" {
		return badge + ": " + text.Line(detail), accent
	}
	return badge, accent
}

func formatPowerSource(ps PowerState) string {
	if !ps.HasBattery {
		return "Mains (no battery)"
	}
	if ps.OnBattery {
		return fmt.Sprintf("Battery (%d%%)", ps.Percent)
	}
	if ps.Percent > 0 {
		return fmt.Sprintf("Mains (%d%%)", ps.Percent)
	}
	return "Mains"
}
