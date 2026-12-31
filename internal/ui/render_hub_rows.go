package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/watch"
)

func renderNowRow(item hubJobItem, now time.Time, selected bool, p palette, width int) string {
	cursor := "  "
	if selected {
		cursor = "> "
	}
	name := text.Line(item.job.Name)
	if !item.running {
		badge := "= paused"
		reason := "paused by " + text.Line(item.job.PausedBy)
		if item.job.Wanted != "" {
			reason += " (" + text.Line(item.job.Wanted) + ")"
		}
		return formatJobColumns(cursor, badge, true, name, reason, false, "", selected, p, width)
	}
	badge := "* working"
	workerName := orDash(text.Line(item.worker))
	model := orDash(text.Line(item.model))
	elapsed := shortDuration(now, item.run.Since)
	findings := len(allFindings(item.job))
	extra := fmt.Sprintf("%s  %s  %s", workerName, model, elapsed)
	if item.job.RetryStatus != "" {
		extra = text.Line(item.job.RetryStatus)
	} else if findings > 0 || item.job.Kind == "review" {
		extra += fmt.Sprintf("  %d %s", findings, plural(findings, "finding", "findings"))
	}
	return formatJobColumns(cursor, badge, true, name, extra, false, "", selected, p, width)
}

func renderNextRow(job queue.Job, machines []watch.Machine, selected bool, p palette, width int) string {
	cursor := "  "
	if selected {
		cursor = "> "
	}
	name := text.Line(job.Name)
	detail := text.Line(job.Kind)
	accentDetail := false
	if job.RetryStatus != "" {
		detail = text.Line(job.RetryStatus)
		accentDetail = true
	} else if job.PinnedWorker != "" {
		pw := text.Line(job.PinnedWorker)
		if !hasSchedulableWorker(machines, job.PinnedWorker) {
			detail = "waits for " + pw
			accentDetail = true
		} else {
			detail = "on " + pw
		}
	} else if job.Wanted != "" {
		wanted := text.Line(job.Wanted)
		if !hasSchedulableModel(machines, job.Wanted) {
			detail = "waits for model " + wanted
			accentDetail = true
		} else {
			detail = "model " + wanted
		}
	}
	return formatJobColumns(cursor, ". waiting", false, name, detail, accentDetail, "", selected, p, width)
}

func renderDoneRow(job queue.Job, settings config.History, now time.Time, selected bool, p palette, width int) string {
	cursor := "  "
	if selected {
		cursor = "> "
	}
	badge, accent := jobBadge(job.Phase, false)
	name := text.Line(job.Name)
	summary := doneResultSummary(job)
	var tags []string
	if age := formatAge(now, job.Ended); age != "" {
		tags = append(tags, age)
	}
	if !job.Seen {
		tags = append(tags, "new")
	}
	if queue.ClearsTomorrow(job, settings, now) {
		tags = append(tags, "clears tomorrow")
	}
	suffix := strings.Join(tags, "  ")
	if width >= 68 {
		model := text.Line(lastModel(job))
		if model != "" && text.Width(suffix)+text.Width(summary)+text.Width(model)+30 <= width {
			summary = model + "  " + summary
		}
	}
	return formatJobColumns(cursor, badge, accent, name, summary, false, suffix, selected, p, width)
}

func formatJobColumns(cursor, badge string, badgeAccent bool, name, detail string, detailAccent bool, suffix string, selected bool, p palette, width int) string {
	if width < 36 {
		parts := []string{badge, name, detail, suffix}
		raw := cursor + text.Fit(joinNonEmpty(parts, " "), max(width-2, 1))
		if width <= 2 {
			raw = text.Fit(joinNonEmpty(parts, " "), width)
		}
		if selected {
			return p.selected(padClean(raw, width))
		}
		return raw
	}
	badgeW := 9
	nameW := 16
	if width < 64 {
		nameW = max((width-2-badgeW-2)/3, 8)
	} else if width >= 100 {
		nameW = 22
	}
	suf := ""
	sufW := 0
	if suffix != "" {
		maxSuf := max(width-2-badgeW-1-nameW-2, 6)
		suf = text.Fit(suffix, maxSuf)
		sufW = text.Width(suf) + 2
	}
	detW := max(width-2-badgeW-1-nameW-1-sufW, 0)
	bPad := text.Pad(badge, badgeW)
	nPad := text.Pad(name, nameW)
	if selected {
		raw := cursor + bPad + " " + nPad
		if detW > 0 {
			raw += " " + text.Pad(detail, detW)
		}
		if suf != "" {
			raw += "  " + suf
		}
		return p.selected(padClean(raw, width))
	}
	line := cursor + paintIf(p, badgeAccent, bPad) + " " + nPad
	if detW > 0 {
		dPad := text.Pad(detail, detW)
		if detailAccent {
			line += " " + p.accent(dPad)
		} else {
			line += " " + p.dim(dPad)
		}
	}
	if suf != "" {
		line += "  " + paintDoneSuffix(suf, p)
	}
	return line
}

func paintDoneSuffix(suffix string, p palette) string {
	if strings.Contains(suffix, "new") || strings.Contains(suffix, "clears tomorrow") {
		return p.accent(suffix)
	}
	return p.dim(suffix)
}

func hasSchedulableWorker(machines []watch.Machine, name string) bool {
	for _, m := range machines {
		if m.Name != name {
			continue
		}
		switch llm.MachineState(strings.ToLower(string(m.State))) {
		case llm.Ready, llm.Available, llm.Working, llm.Starting, llm.Loading, llm.Asleep:
			return true
		}
	}
	return false
}

func hasSchedulableModel(machines []watch.Machine, wanted string) bool {
	for _, m := range machines {
		if m.Model != wanted {
			continue
		}
		switch llm.MachineState(strings.ToLower(string(m.State))) {
		case llm.Ready, llm.Available, llm.Working, llm.Starting, llm.Loading, llm.Asleep:
			return true
		}
	}
	return false
}

func doneResultSummary(job queue.Job) string {
	if job.Phase == queue.Failed {
		findings := len(allFindings(job))
		if findings > 0 {
			return fmt.Sprintf("failed (%d %s, incomplete)", findings, plural(findings, "finding", "findings"))
		}
		if job.Reason != "" {
			return "failed: " + text.Line(job.Reason)
		}
		return "failed (incomplete)"
	}
	if findings := allFindings(job); len(findings) > 0 {
		var r, w, u int
		for _, f := range findings {
			switch f.finding.Verdict {
			case queue.Real:
				r++
			case queue.Wrong:
				w++
			default:
				u++
			}
		}
		base := fmt.Sprintf("%d %s", len(findings), plural(len(findings), "finding", "findings"))
		if r == 0 && w == 0 {
			return base + " [ ]"
		}
		var marks []string
		if r > 0 {
			marks = append(marks, fmt.Sprintf("%dR", r))
		}
		if w > 0 {
			marks = append(marks, fmt.Sprintf("%dW", w))
		}
		if u > 0 {
			marks = append(marks, fmt.Sprintf("%dU", u))
		}
		return fmt.Sprintf("%s (%s)", base, strings.Join(marks, " "))
	}
	if sess := lastTextSession(job); sess != nil {
		return "answer " + verdictBadge(sess.Verdict)
	}
	if hasCleanReview(job) {
		return "0 findings"
	}
	return "done"
}

func joinNonEmpty(parts []string, sep string) string {
	var out []string
	for _, s := range parts {
		if s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, sep)
}
