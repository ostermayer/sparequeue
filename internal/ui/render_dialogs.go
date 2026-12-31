package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/ostermayer/sparequeue/internal/text"
)

func renderJoin(state State, p palette, width, height int) []string {
	if state.JoinDraft != nil {
		allAddrs := strings.Join(append([]string{state.JoinDraft.Address}, state.JoinDraft.Alternates...), ", ")
		lines := []string{
			p.bold(text.Fit("Confirm Join", width)),
			"",
			kvLine("Hub", text.Line(allAddrs), width, p, false),
			kvLine("Key", text.Line(state.JoinDraft.Fingerprint), width, p, false),
			"",
			text.Fit("Jobs from this hub will run on this model.", width),
		}
		if len(state.JoinPublicAddrs) > 0 && !state.JoinPublicOK {
			lines = append(lines,
				"",
				p.accent(text.Fit("Warning: this hub address is not on your private network: "+text.Line(strings.Join(state.JoinPublicAddrs, ", ")), width)),
				p.accent(text.Fit("A public address or host name may point to a computer you do not control.", width)),
				"",
				p.bold(text.Fit("Connect to this public or named address?  y yes  N no", width)),
			)
		} else {
			lines = append(lines, "", p.bold(text.Fit("Join?  y yes  N no", width)))
		}
		return clampLines(lines, height)
	}
	lines := []string{
		p.bold(text.Fit("Join Pool", width)),
		"",
		text.Fit("Paste the invite token from the hub and press Enter.", width),
		p.dim(text.Fit("The hub key fingerprint is checked before the secret is sent.", width)),
		"",
	}
	shown := state.InviteInput
	if shown == "" {
		shown = "(waiting for invite token)"
	} else if len(shown) > 24 {
		// Hide the trailing secret on screen while keeping the prefix recognizable.
		shown = shown[:12] + strings.Repeat("*", min(len(shown)-12, 24))
	}
	lines = append(lines, kvLine("Invite", shown, width, p, state.InviteInput != ""))
	lines = append(lines, "", p.dim(text.Fit("Enter review  Backspace delete  Esc cancel", width)))
	return clampLines(lines, height)
}

func renderInvite(state State, p palette, width, height int) []string {
	lines := []string{
		p.bold(text.Fit("Pool Invite", width)),
		"",
		text.Fit("On the other computer, run sq join and paste this (or press i in sq ui):", width),
		"",
	}
	if state.CreatedInvite != "" {
		lines = append(lines, wrapClean(state.CreatedInvite, width)...)
		lines = append(lines, "")
	}
	if state.InviteListen != "" {
		lines = append(lines, kvLine("Address", text.Line(state.InviteListen), width, p, false))
	}
	if !state.InviteExpires.IsZero() {
		lines = append(lines, kvLine("Expires", state.InviteExpires.Format(time.RFC3339), width, p, false))
	}
	lines = append(lines, "", p.accent(text.Fit("A worker that joins will see the code of the jobs it claims.", width)))
	lines = append(lines, "", p.dim(text.Fit("Press Esc to return.", width)))
	return clampLines(lines, height)
}

func renderModels(state State, p palette, width, height int) []string {
	models := state.Details.Models
	if len(models) == 0 {
		return clampLines([]string{
			p.bold(text.Fit("Models", width)),
			p.dim(text.Fit("Model: choose a number or type a Hugging Face ID (press d).", width)),
			"",
			p.dim(text.Fit("No local GGUF models found. Press d to download by ID.", width)),
		}, height)
	}
	sel := clamp(state.SelectedModel, 0, len(models)-1)
	visible := max(height-5, 1)
	start := scrollStart(sel, len(models), visible)
	end := min(start+visible, len(models))
	lines := []string{
		groupHeader("Models", len(models)-(end-start), p, width),
		p.dim(text.Fit("Model: choose a number or type a Hugging Face ID (press d).", width)),
		"",
	}
	for i := start; i < end; i++ {
		m := models[i]
		cursor := "  "
		if i == sel {
			cursor = "> "
		}
		fit := "fits"
		if !m.Fits {
			fit = "does not fit"
		} else if m.Slow {
			fit = "fits, slow"
		}
		origin := ""
		if m.Place != "" {
			origin = "  [" + text.Line(m.Place) + "]"
		} else if m.External && m.Source != "" {
			origin = "  [" + text.Line(m.Source) + "]"
		}
		mark := ""
		if m.Selected {
			mark = " [selected]"
		}
		row := fmt.Sprintf("%s%d  %s  %s  %s%s%s", cursor, i+1, text.Line(m.Name), formatGiB(m.SizeBytes), fit, origin, mark)
		if i == sel {
			lines = append(lines, p.selected(padClean(row, width)))
		} else {
			lines = append(lines, text.Fit(row, width))
		}
	}
	lines = append(lines, "", p.dim(text.Fit("j/k move  Enter select  d download Hugging Face/GitHub ID  Esc back", width)))
	return clampLines(lines, height)
}

func renderPower(state State, p palette, width, height int) []string {
	s := state.Details.Power.Settings
	if s.OnBattery == "" {
		s = DefaultPowerSettings()
	}
	rows := []struct{ label, value, desc string }{
		{"On battery", s.OnBattery, "ask | pause | continue"},
		{"On power", s.OnPower, "resume | ask | wait"},
		{"Start on battery", s.StartOnBattery, "ask | no | yes"},
		{"Min battery", fmt.Sprintf("%d%%", s.MinBattery), "10 to 100 (always pauses below)"},
		{"Ask seconds", fmt.Sprintf("%ds", s.AskSeconds), "timeout before pause"},
	}
	lines := []string{
		p.bold(text.Fit("Power Settings", width)),
		kvLine("Source", formatPowerSource(state.Details.Power), width, p, state.Details.Power.OnBattery),
		"",
	}
	sel := clamp(state.SelectedPower, 0, len(rows)-1)
	for i, r := range rows {
		cursor := "  "
		if i == sel {
			cursor = "> "
		}
		raw := fmt.Sprintf("%s%-17s %-10s %s", cursor, r.label, r.value, r.desc)
		if i == sel {
			lines = append(lines, p.selected(padClean(raw, width)))
		} else {
			lines = append(lines, text.Fit(raw, width))
		}
	}
	lines = append(lines, "", p.dim(text.Fit("The hub can never change these settings or answer for you.", width)))
	lines = append(lines, p.dim(text.Fit("j/k move  Enter/Left/Right change  Esc back", width)))
	return clampLines(lines, height)
}

func formatGiB(bytes int64) string {
	if bytes <= 0 {
		return "-"
	}
	gib := float64(bytes) / (1024 * 1024 * 1024)
	if gib >= 1 {
		return fmt.Sprintf("%.1f GiB", gib)
	}
	mib := float64(bytes) / (1024 * 1024)
	return fmt.Sprintf("%.0f MiB", mib)
}
