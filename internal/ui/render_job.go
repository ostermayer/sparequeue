package ui

import (
	"fmt"
	"strings"

	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/session"
	"github.com/ostermayer/sparequeue/internal/text"
)

func renderJob(state State, p palette, width, height int) []string {
	job, ok := state.currentJob()
	if !ok {
		return clampLines([]string{
			p.bold(text.Fit("Job", width)),
			p.dim(text.Fit("This job is no longer in the queue.", width)),
		}, height)
	}

	head := jobHeaderLines(state, job, p, width)
	avail := max(height-len(head), 0)
	if avail == 0 {
		return clampLines(head, height)
	}

	findings := allFindings(job)
	textSess := lastTextSession(job)
	var body []string
	switch {
	case len(findings) > 0:
		body = renderFindingsBody(job, findings, state.SelectedFinding, state.Scroll, p, width, avail)
	case job.Phase == queue.Failed:
		body = renderFailedBody(job, state.Scroll, p, width, avail)
	case textSess != nil:
		body = renderTextBody(*textSess, state.Scroll, p, width, avail)
	case hasCleanReview(job):
		body = renderCleanReviewBody(job, state.Scroll, p, width, avail)
	default:
		body = []string{p.dim(text.Fit("No result yet.", width))}
	}
	return clampLines(append(head, body...), height)
}

func jobHeaderLines(state State, job queue.Job, p palette, width int) []string {
	var head []string
	head = append(head, p.bold(text.Fit("Job "+text.Line(job.Name), width)))
	meta := []string{text.Line(job.Kind), string(job.Phase)}
	if job.Revision != "" {
		meta = append(meta, text.Fit(job.Revision, 12))
	}
	if model := activeJobModel(state.Snapshot.Machines, job); model != "" {
		meta = append(meta, text.Line(model))
	}
	head = append(head, p.dim(text.Fit(strings.Join(meta, "  ·  "), width)))
	if job.Reason != "" {
		head = append(head, p.accent(text.Fit("Reason: "+job.Reason, width)))
	}
	if job.NextStep != "" {
		head = append(head, p.dim(text.Fit("Next: "+job.NextStep, width)))
	}
	if job.Phase == queue.Failed {
		head = append(head, p.dim(text.Fit("t Try Again  |  x Try on Another Machine", width)))
	} else if job.Phase == queue.Waiting {
		target := "Any"
		if job.PinnedWorker != "" {
			target = text.Line(job.PinnedWorker)
		}
		head = append(head, p.dim(text.Fit("Machine: "+target+"  (press m to change)", width)))
		if job.PinnedWorker != "" && !hasSchedulableWorker(state.Snapshot.Machines, job.PinnedWorker) {
			head = append(head, p.accent(text.Fit("! "+target+" is not ready; job waits for it.", width)))
		}
	}
	return append(head, "")
}

func hasCleanReview(job queue.Job) bool {
	for _, s := range job.Sessions {
		if s.Ended || len(s.Checked) > 0 {
			return true
		}
	}
	return false
}

func renderCleanReviewBody(job queue.Job, scroll int, p palette, width, height int) []string {
	all := buildCleanReviewLines(job, p, width)
	off := clamp(scroll, 0, max(len(all)-height, 0))
	return clampLines(all[off:min(off+height, len(all))], height)
}

func buildCleanReviewLines(job queue.Job, p palette, width int) []string {
	all := []string{p.bold(text.Fit("0 findings", width))}
	for _, sess := range job.Sessions {
		if len(sess.Checked) == 0 && !sess.Ended {
			continue
		}
		header := fmt.Sprintf("Session %d  %s", sess.Number, orDash(text.Line(sess.Model)))
		all = append(all, "", p.bold(text.Fit(header, width)))
		if sess.Problem != "" {
			all = append(all, p.accent(text.Fit("Problem: "+sess.Problem, width)))
		}
		if len(sess.Checked) > 0 {
			all = append(all, p.dim(text.Fit("Checked", width)))
			for _, place := range sess.Checked {
				item := text.Line(place.File)
				if place.Notes != "" {
					item += ": " + text.Line(place.Notes)
				}
				all = append(all, wrapPrefixed("- ", item, width)...)
			}
		}
	}
	return all
}

func renderFailedBody(job queue.Job, scroll int, p palette, width, height int) []string {
	all := buildFailedLines(job, p, width)
	off := clamp(scroll, 0, max(len(all)-height, 0))
	return clampLines(all[off:min(off+height, len(all))], height)
}

func renderFindingsBody(job queue.Job, findings []findingEntry, selected, scroll int, p palette, width, height int) []string {
	sel := clamp(selected, 0, len(findings)-1)
	listH := min(len(findings)+1, max(height/2, 3))
	if height <= 4 {
		listH = height
	}

	var out []string
	title := fmt.Sprintf("Findings (%d)", len(findings))
	if job.Phase == queue.Failed {
		title += " — incomplete"
	}
	out = append(out, p.bold(text.Fit(title, width)))
	visible := max(listH-1, 1)
	start := scrollStart(sel, len(findings), visible)
	end := min(start+visible, len(findings))
	for i := start; i < end; i++ {
		out = append(out, renderFindingRow(findings[i].finding, i == sel, p, width))
	}

	rem := height - len(out)
	if rem < 2 {
		return clampLines(out, height)
	}
	out = append(out, "")
	rem--

	detail := buildFindingDetail(findings[sel], job, p, width)
	off := clamp(scroll, 0, max(len(detail)-rem, 0))
	out = append(out, detail[off:min(off+rem, len(detail))]...)
	return clampLines(out, height)
}

func renderFindingRow(f queue.Finding, selected bool, p palette, width int) string {
	cursor := "  "
	if selected {
		cursor = "> "
	}
	badge := verdictBadge(f.Verdict)
	sev := shortSeverity(f.Severity)
	id := text.Fit(f.ID, 12)
	loc := text.Line(f.File)
	if f.Line > 0 {
		loc = fmt.Sprintf("%s:%d", loc, f.Line)
	}
	rest := text.Line(f.Title)
	if width >= 64 && loc != "" {
		rest = loc + "  " + rest
	}
	prefix := cursor + badge + " " + id + " "
	head := prefix + sev + " "
	if text.Width(head) >= width {
		raw := cursor + text.Fit(badge+" "+id+" "+sev+" "+rest, max(width-2, 1))
		if selected {
			return p.selected(padClean(raw, width))
		}
		return raw
	}
	restFit := text.Fit(rest, width-text.Width(head))
	if selected {
		return p.selected(padClean(head+restFit, width))
	}
	if f.Severity == session.High {
		return prefix + p.accent(sev) + " " + restFit
	}
	return head + restFit
}

func buildFindingDetail(entry findingEntry, job queue.Job, p palette, width int) []string {
	f := entry.finding
	var lines []string
	loc := text.Line(f.File)
	if f.Line > 0 {
		loc = fmt.Sprintf("%s:%d", loc, f.Line)
	}
	header := fmt.Sprintf("%s %s  %s  (%s)", verdictBadge(f.Verdict), text.Line(f.ID), strings.ToUpper(text.Line(string(f.Severity))), text.Line(entry.model))
	lines = append(lines, p.bold(text.Fit(header, width)))
	if loc != "" {
		lines = append(lines, p.accent(text.Fit(loc, width)))
	}
	if f.Title != "" {
		lines = append(lines, wrapPrefixed("", f.Title, width)...)
	}
	if f.Details != "" {
		lines = append(lines, "", p.bold(text.Fit("Details", width)))
		lines = append(lines, wrapClean(f.Details, width)...)
	}
	if f.Evidence != "" {
		lines = append(lines, "", p.bold(text.Fit("Evidence", width)))
		lines = append(lines, wrapClean(f.Evidence, width)...)
	}
	if f.Suggestion != "" {
		lines = append(lines, "", p.bold(text.Fit("Suggestion", width)))
		lines = append(lines, wrapClean(f.Suggestion, width)...)
	}
	if f.Note != "" {
		lines = append(lines, "", p.bold(text.Fit("Note", width)))
		lines = append(lines, wrapClean(f.Note, width)...)
	}
	for _, sess := range job.Sessions {
		if sess.Number == entry.session && len(sess.Checked) > 0 {
			lines = append(lines, "", p.bold(text.Fit("Checked", width)))
			for _, place := range sess.Checked {
				item := text.Line(place.File)
				if place.Notes != "" {
					item += ": " + text.Line(place.Notes)
				}
				lines = append(lines, wrapPrefixed("- ", item, width)...)
			}
		}
	}
	if job.Phase == queue.Failed {
		lines = append(lines, "")
		lines = append(lines, buildFailedLines(job, p, width)...)
	}
	return lines
}

func renderTextBody(sess queue.Session, scroll int, p palette, width, height int) []string {
	all := buildTextLines(sess, p, width)
	off := clamp(scroll, 0, max(len(all)-height, 0))
	return clampLines(all[off:min(off+height, len(all))], height)
}

func wrapClean(s string, width int) []string {
	// Preserve leading indentation for code snippets and results; clipClean never collapses spaces.
	lines := text.Wrap(s, width)
	for i, line := range lines {
		lines[i] = clipClean(text.Clean(line), width)
	}
	return lines
}

func shortSeverity(s session.Severity) string {
	switch s {
	case session.High:
		return "HIGH"
	case session.Medium:
		return "MED "
	case session.Low:
		return "LOW "
	default:
		return text.Pad(strings.ToUpper(text.Line(string(s))), 4)
	}
}

func wrapPrefixed(prefix, body string, width int) []string {
	pw := text.Width(prefix)
	wrapped := text.Wrap(body, max(width-pw, 2))
	for i, line := range wrapped {
		clean := text.Clean(line)
		if i == 0 {
			wrapped[i] = clipClean(prefix+clean, width)
		} else {
			wrapped[i] = clipClean(strings.Repeat(" ", pw)+clean, width)
		}
	}
	return wrapped
}
