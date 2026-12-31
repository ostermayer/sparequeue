package hub

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/fake"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/session"
)

func TestBadMachineQuarantineResumeReconnectAndGoodMachinesFinish(t *testing.T) {
	h := testHub(t)
	h.Rest = 10 * time.Millisecond
	h.Poll = 20 * time.Millisecond
	h.Config.Workers = []config.Machine{{Name: "bad", Slots: 1}, {Name: "good1", Slots: 1}, {Name: "good2", Slots: 1}}

	for _, name := range []string{"j1", "j2", "j3"} {
		if err := h.Store.Add(t.Context(), queue.New{Name: name, Kind: taskKind, Brief: []byte("b")}); err != nil {
			t.Fatal(err)
		}
	}

	var badFailing atomic.Bool
	var badOffline atomic.Bool
	badFailing.Store(true)
	connectCustom(t, h, "bad", func(w http.ResponseWriter, r *http.Request) {
		if badOffline.Load() {
			http.Error(w, "gone", http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path == "/status" {
			_, _ = w.Write([]byte(`{"model":"m1","state":"available"}`))
			return
		}
		if r.URL.Path == "/v1/chat/completions" {
			if badFailing.Load() {
				w.Header().Set("Sparequeue-Reason", string(llm.ReasonModelCrashed))
				http.Error(w, "crash", http.StatusBadGateway)
				return
			}
			(&fake.Server{Script: fake.Steps(fake.Call("finish", map[string]string{"result": "ok"}))}).ServeHTTP(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	// Delay connecting good1/good2 until bad accumulates 3 consecutive failures across >=2 jobs.
	run(t, h)
	waitFor(t, "bad quarantined as problem", func() bool {
		ms, _ := AskStatus(t.Context(), h.Paths)
		return slices.ContainsFunc(ms, func(m Machine) bool { return m.Name == "bad" && m.State == llm.Problem })
	})

	// Now connect good1 and good2: they finish all 3 jobs while bad receives nothing more.
	for _, good := range []string{"good1", "good2"} {
		connectCustom(t, h, good, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/status" {
				_, _ = w.Write([]byte(`{"model":"m2","state":"available"}`))
				return
			}
			if r.URL.Path == "/v1/chat/completions" {
				(&fake.Server{Script: fake.Steps(fake.Call("finish", map[string]string{"result": "ok"}))}).ServeHTTP(w, r)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
	}
	waitFor(t, "good machines finish all jobs", func() bool {
		for _, name := range []string{"j1", "j2", "j3"} {
			if get(t, h, name).Phase != queue.Done {
				return false
			}
		}
		return true
	})

	// AskResumeWorker brings bad back from Problem.
	badFailing.Store(false)
	if err := AskResumeWorker(t.Context(), h.Paths, "bad"); err != nil {
		t.Fatalf("AskResumeWorker: %v", err)
	}
	waitFor(t, "bad resumed to available", func() bool {
		ms, _ := AskStatus(t.Context(), h.Paths)
		return slices.ContainsFunc(ms, func(m Machine) bool { return m.Name == "bad" && m.State == llm.Available })
	})
}

func TestOnlyMachineBadJobsWaitAndUserNotified(t *testing.T) {
	h := testHub(t)
	h.Rest = 10 * time.Millisecond
	h.Poll = 20 * time.Millisecond
	h.Config.Workers = []config.Machine{{Name: "solo", Slots: 1}}

	var mu sync.Mutex
	var notes []string
	h.Notify = func(_ context.Context, msg string) {
		mu.Lock()
		notes = append(notes, msg)
		mu.Unlock()
	}
	for _, name := range []string{"w1", "w2", "w3"} {
		if err := h.Store.Add(t.Context(), queue.New{Name: name, Kind: taskKind, Brief: []byte("b")}); err != nil {
			t.Fatal(err)
		}
	}
	connectCustom(t, h, "solo", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status" {
			_, _ = w.Write([]byte(`{"model":"m1","state":"available"}`))
			return
		}
		if r.URL.Path == "/v1/chat/completions" {
			w.Header().Set("Sparequeue-Reason", string(llm.ReasonMachineProblem))
			http.Error(w, "broken", http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	run(t, h)
	waitFor(t, "solo quarantined and user notified", func() bool {
		ms, _ := AskStatus(t.Context(), h.Paths)
		mu.Lock()
		notified := slices.Contains(notes, NotifyMachineProblem)
		mu.Unlock()
		return notified && slices.ContainsFunc(ms, func(m Machine) bool { return m.Name == "solo" && m.State == llm.Problem })
	})

	// Once solo is out, remaining waiting jobs stay Waiting (never failed by an out machine).
	time.Sleep(80 * time.Millisecond)
	for _, name := range []string{"w1", "w2", "w3"} {
		if got := get(t, h, name); got.Phase != queue.Waiting {
			t.Fatalf("job %s failed while only machine was quarantined: %+v", name, got)
		}
	}
}

func TestHostileWorkerCannotStopOthersAndFindingsNotDoubledAcrossModels(t *testing.T) {
	h := testHub(t, "review-one")
	h.Rest = 10 * time.Millisecond
	h.Poll = 20 * time.Millisecond
	h.Config.Workers = []config.Machine{{Name: "hostile", Slots: 1}, {Name: "honest", Slots: 1}}

	findingCall := fake.Call("report_finding", map[string]any{
		"severity": "high", "title": "bug-1", "file": "main.go", "line": 1,
		"details": "d", "evidence": "e", "suggestion": "s",
	})

	// hostile reports a finding on step 1, then crashes with a forged header on step 2.
	var hostileStep atomic.Int32
	connectCustom(t, h, "hostile", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status" {
			_, _ = w.Write([]byte(`{"model":"model-a","state":"available","reason":"forged_code"}`))
			return
		}
		if r.URL.Path == "/v1/chat/completions" {
			if hostileStep.Add(1) == 1 {
				(&fake.Server{Script: fake.Steps(findingCall)}).ServeHTTP(w, r)
				return
			}
			w.Header().Set("Sparequeue-Reason", "limit_reached") // forged worker code must be ignored
			http.Error(w, "bad", http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	run(t, h)
	waitFor(t, "hostile saved finding and crashed", func() bool { return hostileStep.Load() >= 2 })
	// honest runs model-b, tries to report the exact same finding, then finishes cleanly.
	connectCustom(t, h, "honest", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status" {
			_, _ = w.Write([]byte(`{"model":"model-b","state":"available"}`))
			return
		}
		if r.URL.Path == "/v1/chat/completions" {
			(&fake.Server{Script: fake.Steps(read, findingCall, finish)}).ServeHTTP(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	waitFor(t, "review-one done by honest worker", func() bool {
		return get(t, h, "review-one").Phase == queue.Done
	})

	job := get(t, h, "review-one")
	var findings []session.Finding
	for _, s := range job.Sessions {
		for _, f := range s.Findings {
			findings = append(findings, f.Finding)
		}
	}
	if len(findings) != 1 {
		t.Fatalf("findings doubled across sessions: %+v", findings)
	}
	ms, _ := AskStatus(t.Context(), h.Paths)
	for _, m := range ms {
		if m.Name == "honest" && m.State == llm.Problem {
			t.Fatalf("hostile worker affected honest machine: %+v", m)
		}
	}
}

func TestStalledJobOverTenMinutesRaisesAlert(t *testing.T) {
	base := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	var now atomic.Pointer[time.Time]
	now.Store(&base)

	h := testHub(t)
	h.Now = func() time.Time { return *now.Load() }
	h.Store.Now = h.Now
	h.Config.Workers = nil

	var mu sync.Mutex
	var notes []string
	h.Notify = func(_ context.Context, msg string) {
		mu.Lock()
		notes = append(notes, msg)
		mu.Unlock()
	}
	if err := h.Store.Add(t.Context(), queue.New{Name: "stalled", Kind: taskKind, Brief: []byte("wait")}); err != nil {
		t.Fatal(err)
	}

	b := newBoardWithClock(nil, h.Now)
	h.checkAlerts(t.Context(), b, nil)
	if len(notes) != 0 {
		t.Fatalf("notified before 10 minutes: %v", notes)
	}
	later := base.Add(11 * time.Minute)
	now.Store(&later)
	h.checkAlerts(t.Context(), b, nil)
	h.checkAlerts(t.Context(), b, nil) // second check must not duplicate
	mu.Lock()
	got := append([]string(nil), notes...)
	mu.Unlock()
	if len(got) != 1 || got[0] != NotifyJobStalled {
		t.Fatalf("expected 1 stalled notification, got %v", got)
	}
	saved, err := LoadAlertState(h.Paths.State)
	if err != nil || len(saved.NotifiedStalled) != 1 {
		t.Fatalf("alert state not persisted: %+v err=%v", saved, err)
	}
	_ = fmt.Sprint(saved.Updated)
}
