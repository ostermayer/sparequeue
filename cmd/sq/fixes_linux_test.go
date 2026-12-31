package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/session"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/worker"
)

func TestHubModelsUsage(t *testing.T) {
	for _, models := range [][]string{nil, {"one", "two"}} {
		cmd, err := parse(append([]string{"workers", "models", "worker-1"}, models...))
		if err != nil || cmd.name != "worker-1" || !slices.Equal(cmd.values, models) {
			t.Fatal(cmd, err)
		}
	}
	if !strings.Contains(usage["workers"], "sq workers models NAME [MODEL ...]") {
		t.Fatal("help")
	}
	for _, args := range [][]string{{"workers", "models"}, {"workers", "models", "!"}, {"workers", "models", "one", "a\nb"}} {
		if _, err := parse(args); err == nil {
			t.Fatal(args)
		}
	}
}

func TestLoginRelativeConfigHome(t *testing.T) {
	home := desktopHome(t)
	t.Chdir(home)
	t.Setenv("XDG_CONFIG_HOME", "relative")
	if err := login("worker", true, "/opt/bin/sq", io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(home, "relative")); !os.IsNotExist(err) {
		t.Error("used relative folder")
	}
	if _, err := os.Stat(filepath.Join(home, ".config/autostart/sparequeue-worker.desktop")); err != nil || !loginEnabled("worker") {
		t.Fatal("missing default user entry", err)
	}
}

func TestListWithoutConfig(t *testing.T) {
	desktopHome(t)
	var out bytes.Buffer
	if code := run(t.Context(), []string{"list"}, &out, &out); code != 0 || !strings.Contains(out.String(), "inactive") {
		t.Fatal(code, out.String())
	}
}

func TestSingleLineShow(t *testing.T) {
	j := queue.Job{Wanted: "a\nb", Sessions: []queue.Session{{Findings: []queue.Finding{{Finding: session.Finding{Title: "c\td\ne"}}}}}}
	var out bytes.Buffer
	if err := show(&out, j, false); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"a\nb", "c\td", "d\ne"} {
		if strings.Contains(out.String(), v) {
			t.Error("raw line breaks", v)
		}
	}
}

func TestDesktopActionsAndPowerPatch(t *testing.T) {
	d := desktopHome(t)
	t.Setenv("PATH", d)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(d, "fake"))
	if err := os.WriteFile(filepath.Join(d, "notify-send"), []byte("#!/bin/sh\necho \"$2\" >> \"$HOME/notices\""), 0700); err != nil {
		t.Fatal(err)
	}
	base, err := os.MkdirTemp("", "f")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	p := config.Paths{Run: base, State: base, Config: filepath.Join(base, "config.json")}
	ln, err := transport.Listen(worker.ControlSocket(p))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ops := make(chan string, 12)
	go transport.Serve(ctx, ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			state := worker.Status{Phase: "paused"}
			state.Power.Settings.Complete()
			json.NewEncoder(w).Encode(state)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/power" {
			ops <- string(body)
		} else {
			ops <- r.URL.Path
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, name := range []string{"start", "pause", "stop"} {
		if name == "stop" {
			os.WriteFile(p.Config, []byte("invalid"), 0600)
		}
		if err := (command{action: "desktop", name: name}).desktop(ctx, p, io.Discard); err != nil {
			t.Error(name, err)
		}
	}
	log, _ := os.ReadFile(filepath.Join(d, "notices"))
	if strings.Contains(string(log), "Worker paused") {
		t.Error("launcher duplicated worker notification")
	}
	cmd := command{action: "worker", name: "power", values: []string{"min_battery=55"}}
	if err := cmd.worker(ctx, p, &config.Worker{}, io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"/available", "/pause", "/stop", `{"min_battery":55}`} {
		select {
		case got := <-ops:
			if got != want {
				t.Errorf("got %q want %q", got, want)
			}
		default:
			t.Error("missing", want)
		}
	}
}
