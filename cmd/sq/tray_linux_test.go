package main

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/tray"
)

func TestTrayCombinedLogin(t *testing.T) {
	d := desktopHome(t)
	p := config.Paths{Run: d, State: d, Config: filepath.Join(d, "config.json")}
	c := iconController{paths: p, exe: "/opt/sparequeue/bin/sq", cfg: &config.Config{Hub: &config.Hub{}, Worker: &config.Worker{}}}
	check := func(hub, worker bool) {
		t.Helper()
		if loginEnabled("hub") != hub || loginEnabled("worker") != worker {
			t.Fatalf("expected hub=%t worker=%t", hub, worker)
		}
		if c.view(t.Context(), false).Login != (hub && worker) {
			t.Fatalf("wrong check mark for hub=%t worker=%t", hub, worker)
		}
	}
	check(false, false)
	for _, role := range []string{"worker", "hub"} {
		if err := login(role, true, c.exe, io.Discard); err != nil {
			t.Fatal(err)
		}
		check(role == "hub", role == "worker")
		if err := c.perform(t.Context(), tray.Item{Action: "login", Value: "true"}); err != nil {
			t.Fatal(err)
		}
		check(true, true)
		if err := c.perform(t.Context(), tray.Item{Action: "login", Value: "false"}); err != nil {
			t.Fatal(err)
		}
		check(false, false)
	}
}

func TestTraySetupOpener(t *testing.T) {
	d := desktopHome(t)
	t.Setenv("PATH", d)
	c := iconController{}
	item := tray.Item{Label: "https://example.org/worker", Action: "setup", Value: "https://example.org/model"}
	if err := c.perform(t.Context(), item); err != nil {
		t.Fatal("without an opener", err)
	}
	const script = "#!/bin/sh\nprintf '%s\\n' \"$#\" \"$@\" > \"$HOME/opened\"\n"
	if err := os.WriteFile(filepath.Join(d, "xdg-open"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := c.perform(t.Context(), item); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		out, err := os.ReadFile(filepath.Join(d, "opened"))
		if len(out) > 0 || time.Now().After(deadline) {
			if err != nil || string(out) != "1\nhttps://github.com/ostermayer/sparequeue/blob/main/docs/desktop.md\n" {
				t.Fatalf("opener received %q, err=%v", out, err)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}
