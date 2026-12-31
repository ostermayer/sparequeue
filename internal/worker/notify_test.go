//go:build linux

package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/llm"
)

func TestLocalNotifications(t *testing.T) {
	d := t.TempDir()
	for _, key := range []string{"HOME", "XDG_RUNTIME_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "PATH"} {
		t.Setenv(key, d)
	}
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(d, "fake"))
	if canNotify(t.Context()) {
		t.Fatal("no notify-send")
	}
	Notify(t.Context(), "Worker paused")
	script := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(d, name), []byte("#!/bin/sh\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	script("notify-send", `if [ "$1" = --help ]; then echo --action; exit; fi
printf '%s\n' "$@" >> "$HOME/log"
if [ "$1" = --wait ]; then echo pause; fi
`)
	script("gdbus", "echo '[]'")
	if canNotify(t.Context()) {
		t.Fatal("missing action capability")
	}
	script("gdbus", "echo \"(['actions'],)\"")
	if !canNotify(t.Context()) {
		t.Fatal("buttons unavailable")
	}
	c := control{ctx: t.Context(), proxy: newProxy("private-model", 1), notify: true}
	c.worker.ReadPower = func(context.Context, bool) Supply { return battery }
	c.power.Settings.Complete()
	c.power.start(time.Now(), battery, true)
	c.proxy.set(llm.Paused, "private-reason")
	c.mu.Lock()
	c.events()
	c.mu.Unlock()
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.power.Question == nil })
	c.mu.Lock()
	c.proxy.set(llm.Problem, "private-error")
	c.events()
	c.mu.Unlock()
	deadline := time.Now().Add(3 * time.Second)
	for {
		b, _ := os.ReadFile(filepath.Join(d, "log"))
		s := string(b)
		if strings.Contains(s, "private") {
			t.Fatal("unsafe notification")
		}
		if strings.Contains(s, "Worker failed") && strings.Contains(s, "Worker paused") && strings.Contains(s, "--action=always-continue") && strings.Contains(s, "On battery (81%)") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(s)
		}
		time.Sleep(time.Millisecond * 10)
	}
}

func TestNotificationServiceAppearsBeforeQuestion(t *testing.T) {
	d := t.TempDir()
	for _, key := range []string{"HOME", "XDG_RUNTIME_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "PATH"} {
		t.Setenv(key, d)
	}
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(d, "fake"))
	c := control{ctx: t.Context(), proxy: newProxy("local", 1)}
	c.power.Settings.Complete()
	c.power.start(time.Now(), mains, false)
	c.worker.ReadPower = func(context.Context, bool) Supply { return battery }
	c.power.last = time.Now().Add(-time.Hour)
	if err := os.WriteFile(filepath.Join(d, "notify-send"), []byte("#!/bin/sh\nif [ \"$1\" = --help ]; then echo --action; elif [ \"$1\" = --wait ]; then echo pause; fi\n"), 0700); err != nil {
		t.Fatal(err)
	}
	c.sample()
	c.mu.Lock()
	ok := c.notify
	c.mu.Unlock()
	if !ok {
		t.Fatal("did not discover new notification service")
	}
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.power.Question == nil })
}
