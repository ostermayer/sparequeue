package ui

import (
	"fmt"
	"strings"

	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/text"
)

func (s *State) viewport() (int, int) {
	w, h := s.Width, s.Height
	if w <= 0 {
		w = defaultWidth
	}
	if h <= 0 {
		h = defaultHeight
	}
	return w, max(h-2, 1)
}

func (s *State) maxHelpScroll() int {
	w, bodyH := s.viewport()
	lines := buildHelpLines(palette{}, w)
	return max(len(lines)-bodyH, 0)
}

func (s *State) maxJobScroll(job queue.Job, findings []findingEntry, textSess *queue.Session) int {
	w, bodyH := s.viewport()
	p := palette{}
	headLines := len(jobHeaderLines(*s, job, p, w))
	avail := max(bodyH-headLines, 1)
	switch {
	case len(findings) > 0:
		sel := clamp(s.SelectedFinding, 0, len(findings)-1)
		listH := min(len(findings)+1, max(avail/2, 3))
		rem := max(avail-listH-1, 1)
		detail := buildFindingDetail(findings[sel], job, p, w)
		return max(len(detail)-rem, 0)
	case job.Phase == queue.Failed:
		all := buildFailedLines(job, p, w)
		return max(len(all)-avail, 0)
	case textSess != nil:
		all := buildTextLines(*textSess, p, w)
		return max(len(all)-avail, 0)
	case hasCleanReview(job):
		all := buildCleanReviewLines(job, p, w)
		return max(len(all)-avail, 0)
	default:
		return 0
	}
}

func buildFailedLines(job queue.Job, p palette, width int) []string {
	all := []string{p.accent(text.Fit("Incomplete — job failed (not a clean result).", width))}
	if job.Diagnosis != "" && job.Diagnosis != job.Reason {
		all = append(all, wrapClean(job.Diagnosis, width)...)
	}
	if len(job.Tries) > 0 {
		all = append(all, "", p.bold(text.Fit("Tries", width)))
		for i, tr := range job.Tries {
			line := fmt.Sprintf("%d. %s  worker=%s  model=%s  steps=%d",
				i+1, tr.Code.Label(), orDash(text.Line(tr.Worker)), orDash(text.Line(tr.Model)), tr.Steps)
			if tr.Detail != "" {
				line += "  " + text.Line(tr.Detail)
			}
			all = append(all, text.Fit(line, width))
		}
	}
	return all
}

func buildTextLines(sess queue.Session, p palette, width int) []string {
	var all []string
	head := fmt.Sprintf("Result %s  %s", verdictBadge(sess.Verdict), orDash(text.Line(sess.Model)))
	all = append(all, p.bold(text.Fit(head, width)))
	if sess.Note != "" {
		all = append(all, p.dim(text.Fit("Note: "+sess.Note, width)))
	}
	if sess.Problem != "" {
		all = append(all, p.accent(text.Fit("Problem: "+sess.Problem, width)))
	}
	all = append(all, "")
	return append(all, wrapClean(sess.Text, width)...)
}

func renderHelp(state State, p palette, width, height int) []string {
	all := buildHelpLines(p, width)
	off := clamp(state.Scroll, 0, max(len(all)-height, 0))
	return clampLines(all[off:min(off+height, len(all))], height)
}

func buildHelpLines(p palette, width int) []string {
	return []string{
		p.bold(text.Fit("Keys", width)),
		helpRow("Up / Down, j / k", "Move selection or scroll", width, p),
		helpRow("PgUp / PgDn", "Scroll by page", width, p),
		helpRow("Enter / Esc", "Open job or go back", width, p),
		helpRow("w / h", "Machines and model counts (hub); history settings", width, p),
		helpRow("u / d", "Move machine up/down (machines view)", width, p),
		helpRow("r / w", "Mark finding real or wrong (job view)", width, p),
		helpRow("g / b", "Mark text result good or bad (job view)", width, p),
		helpRow("i / l", "Join or leave pool (worker); create invite (hub)", width, p),
		helpRow("m / o", "Select/download model or power settings (worker)", width, p),
		helpRow("u / c", "Run dependency setup or cancel active setup", width, p),
		helpRow("a / p / s", "Available/inactive, pause/resume, or stop worker", width, p),
		helpRow("c / p / d / x", "Power question: continue, pause, always, never", width, p),
		helpRow("? / q / Ctrl-C", "Toggle help or quit", width, p),
		"",
		p.bold(text.Fit("States", width)),
		helpRow("+ available / ready", "Machine accepts the next job", width, p),
		helpRow("~ loading / starting", "Model is loading or testing sandbox", width, p),
		helpRow("* working", "Machine runs a job now", width, p),
		helpRow("= paused", "Paused by user or battery policy", width, p),
		helpRow("! problem", "Needs attention before work resumes", width, p),
		helpRow("- inactive / gone", "Machine is disconnected or inactive", width, p),
		helpRow("z asleep", "Model left memory while idle", width, p),
		helpRow(". waiting", "Job waits in the queue", width, p),
		helpRow("+ done / ! failed", "Job finished or hit a limit", width, p),
		"",
		p.bold(text.Fit("Marks", width)),
		helpRow("[ ]", "Unchecked", width, p),
		helpRow("[R] / [W]", "Finding marked real or wrong", width, p),
		helpRow("[G] / [B]", "Text result marked good or bad", width, p),
	}
}

func helpRow(key, desc string, width int, p palette) string {
	if width < 24 {
		return text.Fit(key+" "+desc, width)
	}
	if width < 48 {
		keyW := min(16, width/2-1)
		return p.bold(text.Pad(key, keyW)) + " " + text.Fit(desc, width-keyW-1)
	}
	return p.bold(text.Pad(key, 20)) + " " + text.Fit(desc, width-21)
}

func renderModelCount(c queue.Count, p palette, width int) string {
	unit := "jobs"
	if c.Jobs == 1 {
		unit = "job"
	}
	parts := []string{fmt.Sprintf("%d %s", c.Jobs, unit)}
	if c.Real > 0 || c.Wrong > 0 {
		parts = append(parts, fmt.Sprintf("%dR %dW", c.Real, c.Wrong))
	}
	if c.Good > 0 || c.Bad > 0 {
		parts = append(parts, fmt.Sprintf("%dG %dB", c.Good, c.Bad))
	}
	if c.Unchecked > 0 {
		parts = append(parts, fmt.Sprintf("%dU", c.Unchecked))
	}
	if width < 32 {
		return p.dim(text.Fit(text.Line(c.Model)+" "+strings.Join(parts, " "), width))
	}
	modelW := min(18, max(width/3, 10))
	rest := strings.Join(parts, "  ")
	return p.dim("  " + text.Pad(c.Model, modelW) + " " + clipClean(rest, max(width-modelW-3, 1)))
}
