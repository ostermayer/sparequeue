package worker

import (
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
)

type Supply struct {
	HasBattery bool `json:"has_battery"`
	OnBattery  bool `json:"on_battery"`
	Percent    int  `json:"percent"` // -1 means unknown
}
type Question struct {
	ID       string    `json:"id"`
	Prompt   string    `json:"prompt"`
	Deadline time.Time `json:"deadline"`
}
type PowerState struct {
	Supply
	Settings config.Power `json:"settings"`
	Question *Question    `json:"question,omitempty"`
}
type Answer struct {
	ID     string `json:"id"`
	Choice string `json:"choice"`
}
type policy struct {
	PowerState
	active, manual, waiting, starting bool
	mainsOnly                         bool
	change, last                      time.Time
}

const debounce = 5 * time.Second

func (p *policy) hardLow(s Supply) bool {
	return s.OnBattery && (p.mainsOnly || s.Percent < 0 || s.Percent <= p.Settings.MinBattery)
}
func (p *policy) low() bool { return p.hardLow(p.Supply) }
func (p *policy) reason() string {
	switch {
	case p.manual:
		return "by user"
	case p.low() && p.Percent < 0:
		return "battery level unknown"
	case p.low() && !p.mainsOnly:
		return "low battery"
	case p.waiting && p.OnBattery:
		return "on battery"
	case p.waiting:
		return "waiting for resume"
	}
	return ""
}

func (p *policy) start(now time.Time, s Supply, listener bool) {
	p.active, p.starting = true, true
	p.Supply, p.last, p.change = s, now, time.Time{}
	p.decide(now, listener)
}

// Ignore brief power changes. Recheck immediately across a sleep gap,
// including when the monotonic clock stopped during suspend.
func (p *policy) sample(now time.Time, s Supply, listener bool) {
	gap := now.Round(0).Sub(p.last.Round(0))
	p.last = now
	if !p.active {
		p.Supply = s
		return
	}
	// Hard power cutoffs (mains_power_only, min_battery, unknown battery) act immediately.
	if p.hardLow(s) {
		p.change = time.Time{}
		p.Supply, p.starting = s, false
		p.Question = nil
		p.waiting = true
		return
	}
	wasLow := p.low()
	if s.OnBattery != p.OnBattery {
		if p.change.IsZero() {
			p.change = now
		}
		if now.Sub(p.change) >= debounce || gap > debounce || gap < 0 {
			p.change = time.Time{}
			p.Supply, p.starting = s, false
			p.decide(now, listener)
		}
	} else {
		p.change = time.Time{}
		p.Supply = s
		if wasLow {
			p.decide(now, listener)
		}
	}
	if p.low() || p.Question != nil && (!listener || !now.Before(p.Question.Deadline)) {
		p.Question = nil
		p.waiting = true
	}
}
func (p *policy) action() string {
	if !p.OnBattery {
		if p.starting || !p.HasBattery {
			return "resume"
		}
		return p.Settings.OnPower
	}
	if p.starting {
		return p.Settings.StartOnBattery
	}
	return p.Settings.OnBattery
}

func (p *policy) applySettings(now time.Time, next config.Power, listener bool) {
	wasLow := p.low()
	wasAct := p.action()
	onBatteryChanged := p.active && p.OnBattery && next.OnBattery != p.Settings.OnBattery
	if onBatteryChanged {
		p.starting = false
	}
	p.Settings = next
	if p.active && (p.low() != wasLow || p.action() != wasAct || onBatteryChanged) {
		p.decide(now, listener)
	}
}

func (p *policy) decide(now time.Time, listener bool) {
	wasWaiting := p.waiting
	p.Question = nil
	p.waiting = p.manual || p.low()
	// Returning power only changes a decision to wait on battery.
	if !p.active || p.waiting || !p.OnBattery && !wasWaiting {
		return
	}
	prompt := "Power is back. Resume work?"
	if p.OnBattery {
		prompt = fmt.Sprintf("On battery (%d%%). Work anyway?", p.Percent)
	}
	switch p.action() {
	case "ask":
		p.waiting = true
		if listener {
			p.Question = &Question{rand.Text(), prompt, now.UTC().Add(time.Duration(p.Settings.AskSeconds) * time.Second)}
		}
	case "wait", "no", "pause":
		p.waiting = true
	}
}
func (p *policy) answer(now time.Time, a Answer) error {
	if p.Question == nil || p.Question.ID != a.ID || !now.Before(p.Question.Deadline) || p.low() {
		return errors.New("this power question has closed")
	}
	switch a.Choice {
	case "continue", "pause":
	case "always-continue", "always-pause":
		yes := a.Choice == "always-continue"
		if !p.OnBattery {
			p.Settings.OnPower = choose(yes, "resume", "wait")
		} else if p.starting {
			p.Settings.StartOnBattery = choose(yes, "yes", "no")
		} else {
			p.Settings.OnBattery = choose(yes, "continue", "pause")
		}
	default:
		return errors.New("choose continue, pause, always-continue or always-pause")
	}
	p.Question = nil
	p.waiting = a.Choice == "pause" || a.Choice == "always-pause"
	return nil
}
func choose(b bool, yes, no string) string {
	if b {
		return yes
	}
	return no
}
