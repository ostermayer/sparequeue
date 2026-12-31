package config

import (
	"errors"
	"time"
)

type Power struct {
	OnBattery      string `json:"on_battery,omitempty"`
	OnPower        string `json:"on_power,omitempty"`
	StartOnBattery string `json:"start_on_battery,omitempty"`
	MinBattery     int    `json:"min_battery,omitempty"`
	AskSeconds     int    `json:"ask_seconds,omitempty"`
}

func (p *Power) Complete() error {
	if p.OnBattery == "" {
		p.OnBattery = "ask"
	}
	if p.StartOnBattery == "" {
		p.StartOnBattery = "ask"
	}
	if p.OnPower == "" {
		p.OnPower = "resume"
	}
	if p.MinBattery == 0 {
		p.MinBattery = 40
	}
	if p.AskSeconds == 0 {
		p.AskSeconds = 60
	}
	return p.Check()
}

func (p Power) Check() error {
	switch p.OnBattery {
	case "ask", "continue", "pause":
	default:
		return errors.New("on_battery must be ask, continue or pause")
	}
	switch p.OnPower {
	case "ask", "resume", "wait":
	default:
		return errors.New("on_power must be resume, ask or wait")
	}
	switch p.StartOnBattery {
	case "ask", "yes", "no":
	default:
		return errors.New("start_on_battery must be ask, yes or no")
	}
	if p.MinBattery < 10 || p.MinBattery > 100 {
		return errors.New("min_battery must be 10 to 100")
	}
	if p.AskSeconds < 1 || p.AskSeconds > 86400 {
		return errors.New("ask_seconds must be 1 to 86400")
	}
	return nil
}

func (w Worker) Idle() time.Duration {
	if w.IdleMinutes == nil {
		return 2 * time.Minute
	}
	return time.Duration(*w.IdleMinutes) * time.Minute
}
