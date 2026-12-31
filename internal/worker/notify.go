package worker

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// Use only fixed strings in notifications. Diagnostics belong on the local socket.
func canNotify(ctx context.Context) bool {
	if runtime.GOOS != "linux" || os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, "notify-send", "--help").Output()
	if err != nil || !strings.Contains(string(b), "--action") {
		return false
	}
	if _, err := exec.LookPath("gdbus"); err == nil {
		b, err = exec.CommandContext(ctx, "gdbus", "call", "--session", "--dest", "org.freedesktop.Notifications", "--object-path", "/org/freedesktop/Notifications", "--method", "org.freedesktop.Notifications.GetCapabilities").Output()
		return err == nil && strings.Contains(string(b), "actions")
	}
	return true
}

func Notify(ctx context.Context, message string) {
	if runtime.GOOS != "linux" || os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, "notify-send", "SpareQueue", message).Run()
}

func (c *control) closePrompt() {
	if c.dismiss != nil {
		c.dismiss()
		c.dismiss = nil
	}
	c.lastQuestion = ""
}

// The desktop notification service may start after a login worker.
func (c *control) checkListener() {
	q := c.power.Question
	if q == nil || q.ID == c.terminalQuestion {
		return
	}
	if q.ID != c.checkedQuestion {
		var ok bool
		c.outside(func() { ok = canNotify(c.ctx) })
		c.notify, c.checkedQuestion = ok, q.ID
	}
	if !c.listening() || !time.Now().Before(q.Deadline) {
		c.power.Question = nil
		c.power.waiting = true
	}
}

func (c *control) events() {
	state := string(c.proxy.state())
	if state == "available" && c.proxy.offline.Load() && !c.proxy.accepted.Load() {
		state = "problem"
	}
	q := c.power.Question
	if q == nil || q.ID != c.lastQuestion {
		c.closePrompt()
	}
	if q != nil {
		state = "asking"
		if c.notify && q.ID != c.terminalQuestion && q.ID != c.lastQuestion {
			ctx, cancel := context.WithDeadline(c.ctx, q.Deadline)
			c.lastQuestion, c.dismiss = q.ID, cancel
			go c.prompt(ctx, *q)
		}
	}
	if state == c.lastPhase {
		return
	}
	switch {
	case state == "paused":
		go Notify(c.ctx, "Worker paused")
	case state == "problem":
		go Notify(c.ctx, "Worker failed. Open SpareQueue for details.")
	case state != "asking" && (c.lastPhase == "paused" || c.lastPhase == "asking"):
		go Notify(c.ctx, "Worker resumed")
	}
	c.lastPhase = state
}

func (c *control) prompt(ctx context.Context, q Question) {
	b, err := exec.CommandContext(ctx, "notify-send", "--wait", "--action=continue=Continue", "--action=pause=Pause", "--action=always-continue=Always continue", "--action=always-pause=Always pause", "SpareQueue", q.Prompt).Output()
	c.lockChange()
	defer c.mu.Unlock()
	if ctx.Err() != nil || c.lastQuestion != q.ID {
		return
	}
	choice := strings.TrimSpace(string(b))
	if err != nil || choice == "" {
		if time.Now().Before(c.observer) {
			return
		}
		choice = "pause"
	}
	_ = c.change("/power/answer", func(v any) error { *v.(*Answer) = Answer{q.ID, choice}; return nil })
}
