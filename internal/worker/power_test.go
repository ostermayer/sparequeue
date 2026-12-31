package worker

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
)

var mains = Supply{true, false, 82}
var battery = Supply{true, true, 81}

func TestPowerTransitions(t *testing.T) {
	for _, start := range []string{"ask", "yes", "no"} {
		for _, off := range []string{"ask", "pause", "continue"} {
			for _, on := range []string{"ask", "wait", "resume"} {
				initial := config.Power{OnBattery: off, StartOnBattery: start, OnPower: on, MinBattery: 40, AskSeconds: 60}
				p := policy{PowerState: PowerState{Settings: initial}}
				now := time.Now()
				check := func(action string) {
					t.Helper()
					if (p.Question != nil) != (action == "ask") || (p.reason() == "") != (action == "yes" || action == "continue" || action == "resume") {
						t.Fatalf("%s: %+v", action, p)
					}
				}
				edge := func(s Supply) {
					for range 6 {
						now = now.Add(time.Second)
						p.sample(now, s, true)
					}
				}
				p.start(now, battery, true)
				check(start)
				edge(mains)
				if start == "yes" {
					check("resume")
				} else {
					check(on)
				}
				edge(battery)
				check(off)
				p.sample(now, Supply{true, true, 40}, true)
				check("pause")
				p.manual = true
				edge(mains)
				check("pause")
				p = policy{PowerState: PowerState{Settings: initial}}
				p.start(now, battery, false)
				if p.Question != nil || (p.reason() == "") != (start == "yes") {
					t.Error("unattended restart")
				}
			}
		}
	}
}

func TestPowerAnswersAndDebounce(t *testing.T) {
	var p policy
	p.Settings.Complete()
	now := time.Now()
	p.start(now, mains, true)
	p.sample(now.Add(time.Second), battery, true)
	p.sample(now.Add(5*time.Second), mains, true)
	if p.reason() != "" {
		t.Error("short change")
	}
	p.start(now, battery, true)
	q := *p.Question
	if p.answer(q.Deadline, Answer{q.ID, "continue"}) == nil {
		t.Error("late answer")
	}
	p.sample(q.Deadline, battery, true)
	if p.Question != nil || p.reason() == "" {
		t.Error("timeout")
	}
	p.start(now, battery, true)
	if p.answer(now, Answer{q.ID, "pause"}) == nil {
		t.Fatal("old question")
	}
	if err := p.answer(now, Answer{p.Question.ID, "always-continue"}); err != nil || p.Settings.StartOnBattery != "yes" || p.waiting {
		t.Error(err)
	}
	p.sample(now.Add(time.Hour), mains, true)
	p.sample(now.Add(2*time.Hour), battery, true)
	if p.Question == nil {
		t.Fatal("sleep")
	}
	if err := p.answer(now.Add(2*time.Hour), Answer{p.Question.ID, "continue"}); err != nil {
		t.Fatal(err)
	}
	p.sample(now.Add(2*time.Hour), Supply{true, true, 12}, true)
	if p.reason() == "" {
		t.Fatal("low battery override failed")
	}
}

func TestPowerAnswerSurvivesUnrelatedSetting(t *testing.T) {
	c := control{ctx: t.Context(), observer: time.Now().Add(time.Hour)}
	c.worker.ReadPower = func(context.Context, bool) Supply { return battery }
	c.worker.Paths.Config = filepath.Join(t.TempDir(), "config.json")
	c.worker.Config = DefaultConfig(config.Paths{State: t.TempDir()})
	c.power.Settings.Complete()
	c.power.start(time.Now(), battery, true)
	if err := c.power.answer(time.Now(), Answer{c.power.Question.ID, "continue"}); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.change("/power", func(v any) error { v.(*config.Power).AskSeconds = 30; return nil }); err != nil {
		t.Fatal(err)
	}
	if c.power.reason() != "" || c.power.Question != nil {
		t.Fatal("changing timeout asked a second time")
	}
}

func TestLinuxMultipleBatteries(t *testing.T) {
	dir := t.TempDir()
	for name, n := range map[string]string{"BAT0": "82", "BAT1": "40", "mouse": "7"} {
		d := filepath.Join(dir, name)
		if err := os.Mkdir(d, 0700); err != nil {
			t.Fatal(err)
		}
		for key, value := range map[string]string{"type": "Battery", "capacity": n, "status": "Discharging", "scope": choose(name == "mouse", "Device", "System")} {
			if err := os.WriteFile(filepath.Join(d, key), []byte(value), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := linuxSupply(dir, false); got != (Supply{true, true, 40}) {
		t.Fatal(got)
	}
}
