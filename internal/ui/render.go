package ui

import (
	"strings"
	"time"

	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/watch"
)

// Render draws state into exactly height lines, each at most width display columns wide.
func Render(state State, width, height int) []string {
	if width < 1 {
		width = 1
	}
	if height < 1 {
		return nil
	}
	p := palette{color: state.Color}
	if height == 1 {
		return []string{renderHeader(state, p, width)}
	}
	if height == 2 {
		return []string{renderHeader(state, p, width), renderFooter(state, p, width)}
	}

	bodyH := height - 2
	var body []string
	switch state.View {
	case ViewHelp:
		body = renderHelp(state, p, width, bodyH)
	case ViewJob:
		body = renderJob(state, p, width, bodyH)
	case ViewJoin:
		body = renderJoin(state, p, width, bodyH)
	case ViewInvite:
		body = renderInvite(state, p, width, bodyH)
	case ViewApprove:
		body = renderApprove(state, p, width, bodyH)
	case ViewModels:
		body = renderModels(state, p, width, bodyH)
	case ViewModelInput:
		body = renderModelInput(state, p, width, bodyH)
	case ViewPower:
		body = renderPower(state, p, width, bodyH)
	case ViewMachines:
		body = renderMachinesView(state, p, width, bodyH)
	case ViewHistory:
		body = renderHistory(state, p, width, bodyH)
	default:
		if state.Snapshot.Role == watch.Worker {
			body = renderWorker(state, p, width, bodyH)
		} else {
			body = renderHub(state, p, width, bodyH)
		}
	}

	lines := make([]string, 0, height)
	lines = append(lines, renderHeader(state, p, width))
	for i := 0; i < bodyH; i++ {
		if i < len(body) {
			lines = append(lines, body[i])
		} else {
			lines = append(lines, "")
		}
	}
	lines = append(lines, renderFooter(state, p, width))
	return lines
}

func renderHeader(state State, p palette, width int) string {
	role := "hub"
	if state.Snapshot.Role == watch.Worker {
		role = "worker"
	}
	status := "running"
	if !state.Snapshot.Running {
		status = "stopped"
	}
	left := "SpareQueue  " + role + " (" + status + ")"
	right := "? help  q quit"
	if width < 48 {
		left = "SpareQueue " + role
		right = "? q"
	}
	leftW := max(width-text.Width(right)-1, 1)
	if text.Width(left) > leftW {
		left = text.Fit(left, leftW)
	}
	gap := width - text.Width(left) - text.Width(right)
	if gap < 1 {
		return p.bold(text.Fit(left, width))
	}
	return p.bold(left) + strings.Repeat(" ", gap) + p.dim(right)
}

func renderFooter(state State, p palette, width int) string {
	if state.hasConfirm() {
		return p.accent(clipClean(state.confirmPrompt(), width))
	}
	if state.Notice != "" {
		return p.accent(text.Fit(state.Notice, width))
	}
	var hint string
	switch state.View {
	case ViewHelp:
		hint = "Up/Down scroll  Esc back  q quit"
	case ViewJoin:
		if state.JoinDraft != nil {
			hint = "y yes  n/Enter/Esc cancel"
		} else {
			hint = "Paste invite  Enter review  Esc cancel"
		}
	case ViewInvite:
		hint = "Esc back  q quit"
	case ViewApprove:
		hint = "Type code + Enter approve  Enter wait  x refuse  Esc back"
	case ViewModels:
		hint = "j/k move  Enter select  d download ID  Esc back"
	case ViewModelInput:
		hint = "Type Hugging Face or GitHub ID  Enter download  Esc back"
	case ViewPower:
		hint = "j/k move  Enter/Left/Right change  Esc back"
	case ViewMachines:
		hint = "j/k select  u/d move up/down  Esc back  ? help  q quit"
	case ViewHistory:
		hint = "j/k move  Left/Right change  Enter save  c clear  Esc back"
	case ViewJob:
		job, ok := state.currentJob()
		if ok && job.Phase == queue.Failed {
			hint = "t try again  x other machine  j/k move  Esc back  ? help"
		} else if ok && job.Phase == queue.Waiting {
			hint = "m machine  j/k scroll  Esc back  ? help"
		} else if ok && lastTextSession(job) != nil && len(allFindings(job)) == 0 {
			hint = "j/k scroll  g good  b bad  Esc back  ? help"
		} else {
			hint = "j/k move  r real  w wrong  Esc back  ? help"
		}
	default:
		if state.Snapshot.Role == watch.Worker {
			hint = "u setup  i join  m model  a avail  p pause  o power  h history  s stop  ? help"
		} else {
			hint = "j/k move  Enter open  w machines  h history  i invite  v approve  ? help  q quit"
		}
	}
	return p.dim(clipClean(hint, width))
}

func renderMachine(m watch.Machine, now time.Time, p palette, width int) []string {
	badge, accent := machineBadge(m.State)
	name := text.Line(m.Name)
	model := orDash(text.Line(m.Model))

	if width < 68 {
		if width < 24 {
			return []string{paintIf(p, accent, text.Fit(name+" "+badge, width))}
		}
		stateW := 10
		nameW := width - stateW - 1
		line := text.Pad(name, nameW) + " " + paintIf(p, accent, text.Pad(badge, stateW))
		out := []string{line}
		for _, r := range m.Jobs {
			info := formatRunning(r, now)
			out = append(out, p.dim("  "+text.Fit(info, max(width-2, 1))))
		}
		return out
	}

	nameW, modelW, stateW := 14, 18, 11
	if width >= 100 {
		nameW, modelW = 18, 24
	}
	restW := max(width-nameW-modelW-stateW-3, 8)
	firstJob := ""
	if len(m.Jobs) > 0 {
		firstJob = formatRunning(m.Jobs[0], now)
	}
	line := text.Pad(name, nameW) + " " + p.dim(text.Pad(model, modelW)) + " " +
		paintIf(p, accent, text.Pad(badge, stateW)) + " " + text.Fit(firstJob, restW)
	out := []string{line}
	for i := 1; i < len(m.Jobs); i++ {
		prefix := strings.Repeat(" ", nameW+modelW+stateW+3)
		out = append(out, prefix+text.Fit(formatRunning(m.Jobs[i], now), restW))
	}
	return out
}
