package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/watch"
)

func machineBadge(state llm.MachineState) (string, bool) {
	switch strings.ToLower(string(state)) {
	case string(llm.Ready):
		return "+ ready", false
	case "available":
		return "+ available", false
	case string(llm.Working):
		return "* working", true
	case string(llm.Starting):
		return "~ starting", false
	case "loading":
		return "~ loading", false
	case string(llm.Asleep):
		return "z asleep", false
	case "paused":
		return "= paused", true
	case "problem":
		return "! problem", true
	case "inactive":
		return "- inactive", false
	case string(llm.Gone):
		return "- gone", false
	default:
		return "? " + text.Line(string(state)), false
	}
}

func jobBadge(phase queue.Phase, running bool) (string, bool) {
	if running {
		return "* working", true
	}
	switch phase {
	case queue.Waiting:
		return ". waiting", false
	case queue.Done:
		return "+ done", false
	case queue.Failed:
		return "! failed", true
	default:
		return "? " + text.Line(string(phase)), false
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func formatAge(now, ts time.Time) string {
	if ts.IsZero() || now.IsZero() {
		return ""
	}
	d := max(now.Sub(ts), 0)
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

func formatDurationMS(ms int64) string {
	if ms <= 0 {
		return "0s"
	}
	d := time.Duration(ms) * time.Millisecond
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
}

func verdictBadge(v queue.Verdict) string {
	switch v {
	case queue.Real:
		return "[R]"
	case queue.Wrong:
		return "[W]"
	case queue.Good:
		return "[G]"
	case queue.Bad:
		return "[B]"
	default:
		return "[ ]"
	}
}

func runningJobModelMap(machines []watch.Machine) map[string]string {
	m := map[string]string{}
	for _, one := range machines {
		for _, job := range one.Jobs {
			m[job.Name] = one.Model
		}
	}
	return m
}

func activeJobModel(machines []watch.Machine, job queue.Job) string {
	if m := runningJobModelMap(machines)[job.Name]; m != "" {
		return m
	}
	return lastModel(job)
}

// lastModel prefers the ended session with the latest timestamp, then latest active session, then Wanted.
func lastModel(job queue.Job) string {
	var bestEnded, bestAny *queue.Session
	for i := range job.Sessions {
		s := &job.Sessions[i]
		if s.Model == "" {
			continue
		}
		if s.Ended && (bestEnded == nil || s.Last.After(bestEnded.Last) || (s.Last.Equal(bestEnded.Last) && s.Number > bestEnded.Number)) {
			bestEnded = s
		}
		if bestAny == nil || s.Last.After(bestAny.Last) || (s.Last.Equal(bestAny.Last) && s.Number > bestAny.Number) {
			bestAny = s
		}
	}
	if bestEnded != nil {
		return bestEnded.Model
	}
	if bestAny != nil {
		return bestAny.Model
	}
	return job.Wanted
}

func formatRunning(r watch.Running, now time.Time) string {
	parts := []string{text.Line(r.Name), shortDuration(now, r.Since)}
	if r.Speed > 0 {
		parts = append(parts, formatSpeed(r.Speed))
	}
	return strings.Join(parts, "  ")
}

func formatSpeed(speed float64) string {
	if speed <= 0 {
		return ""
	}
	return fmt.Sprintf("%.0f t/s", speed)
}

func shortDuration(now, since time.Time) string {
	if since.IsZero() {
		return "-"
	}
	d := max(now.Sub(since), 0)
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
}

func kvLine(label, value string, width int, p palette, accent bool) string {
	keyW := min(10, width/3)
	if width <= keyW+1 || keyW < 4 {
		return paintIf(p, accent, text.Fit(label+": "+value, width))
	}
	val := text.Fit(value, width-keyW-1)
	return p.dim(text.Pad(label, keyW)) + " " + paintIf(p, accent, val)
}

func paintIf(p palette, accent bool, s string) string {
	if accent {
		return p.accent(s)
	}
	return s
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func scrollStart(selected, total, visible int) int {
	if total <= visible || selected < visible/2 {
		return 0
	}
	start := selected - visible/2
	if start+visible > total {
		start = total - visible
	}
	return max(start, 0)
}

func clampLines(lines []string, height int) []string {
	if len(lines) > height {
		return lines[:height]
	}
	return lines
}

// padClean pads a pre-cleaned row with trailing spaces without collapsing internal column alignment.
func padClean(s string, width int) string {
	s = clipClean(s, width)
	return s + strings.Repeat(" ", max(width-text.Width(s), 0))
}

// clipClean truncates a clean static or pre-cleaned string to width columns, preserving internal spaces.
func clipClean(s string, width int) string {
	var marks int
	s = text.LimitMarks(s, &marks)
	if text.Width(s) <= width {
		return s
	}
	if width < 1 {
		return ""
	}
	used := 0
	for i, r := range s {
		w := text.Width(string(r))
		if used+w > width-1 {
			return s[:i] + "~"
		}
		used += w
	}
	return s
}

type findingEntry struct {
	session int
	model   string
	finding queue.Finding
}

func allFindings(job queue.Job) []findingEntry {
	var out []findingEntry
	for _, sess := range job.Sessions {
		for _, f := range sess.Findings {
			out = append(out, findingEntry{session: sess.Number, model: sess.Model, finding: f})
		}
	}
	return out
}

func lastTextSession(job queue.Job) *queue.Session {
	for i := len(job.Sessions) - 1; i >= 0; i-- {
		if job.Sessions[i].Text != "" {
			return &job.Sessions[i]
		}
	}
	return nil
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
