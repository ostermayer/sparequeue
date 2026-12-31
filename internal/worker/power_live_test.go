package worker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
)

func TestLocalPowerControls(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	w, _ := testWorker(t)
	w.ReadPower = func(context.Context, bool) Supply { return battery }
	// A combined installation must keep its hub when it saves a choice.
	w.Paths.Config = filepath.Join(w.Home, "config.json")
	writeLocalConfig(t, w)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- w.Serve(ctx, false) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	waitFor(t, func() bool { _, err := Observe(ctx, w.Paths); return err == nil })
	post := func(path string, body any) {
		t.Helper()
		if err := Post(ctx, w.Paths, path, body, nil); err != nil {
			t.Fatal(err)
		}
	}
	status := func() Status {
		s, err := AskStatus(ctx, w.Paths)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	post("/available", map[string]bool{"available": true, "terminal": true})
	s := status()
	q := s.Power.Question
	if s.Phase != "paused" || q == nil || q.Prompt != "On battery (81%). Work anyway?" {
		t.Fatal(s)
	}
	post("/power/answer", Answer{q.ID, "always-pause"})
	if Post(ctx, w.Paths, "/power/answer", Answer{q.ID, "continue"}, nil) == nil {
		t.Fatal("duplicate answer")
	}
	post("/power", map[string]int{"min_battery": 90})
	post("/resume", nil)
	if s := status(); s.Detail != "low battery" || s.Loaded {
		t.Fatal(s)
	}
	cfg, err := config.Load(w.Paths.Config)
	if err != nil || cfg.Hub == nil || cfg.Worker.StartOnBattery != "no" || cfg.Worker.MinBattery != 90 {
		t.Fatalf("%v %v", cfg, err)
	}
	post("/pause", nil)
	post("/power", map[string]any{"min_battery": 10, "start_on_battery": "yes"})
	if !status().Manual {
		t.Fatal("lost manual pause")
	}
}

func writeLocalConfig(t *testing.T, w *Worker) {
	t.Helper()
	cfg := config.Config{Hub: &config.Hub{Workers: []config.Machine{{Name: w.Config.Name}}}, Worker: &w.Config}
	if err := files.WriteJSON(w.Paths.Config, cfg); err != nil {
		t.Fatal(err)
	}
}

func TestHubCannotAnswer(t *testing.T) {
	p := newProxy("m", 1)
	for _, path := range []string{"/power", "/power/answer", "/resume", "/available"} {
		out := httptest.NewRecorder()
		p.ServeHTTP(out, httptest.NewRequest(http.MethodPost, path, nil))
		if out.Code != 404 {
			t.Fatal(path, out.Code)
		}
	}
}
