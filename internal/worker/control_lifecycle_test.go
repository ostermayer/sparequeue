package worker

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/history"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/setup"
)

func TestDeliberateStopSignalsStoppedAndWaitsForFinished(t *testing.T) {
	// Case 1: active job -> GET /status reports inactive+stopped, pre-stream chat gets Sparequeue-Reason: stopped,
	// link stays open until POST /finished arrives, then disconnects promptly.
	p := newProxy("m1", 1)
	p.set(llm.Available, "")
	cy := &cycle{ctx: t.Context(), cancel: func() {}, done: make(chan struct{}), released: make(chan struct{}, 1)}
	close(cy.done)
	p.cycle.Store(cy)
	p.jobs["job-1"] = history.WorkerJob{Name: "job-1", Model: "m1", Started: time.Now().UTC()}

	linkDone := make(chan struct{})
	var disconnected atomic.Bool
	c := &control{
		ctx:        t.Context(),
		proxy:      p,
		disconnect: func() { disconnected.Store(true); close(linkDone) },
		linkDone:   linkDone,
	}

	inactDone := make(chan struct{})
	go func() {
		c.lockChange()
		c.inactive()
		c.mu.Unlock()
		close(inactDone)
	}()

	// Wait for proxy state to become inactive while link stays open for POST /finished.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, httptest.NewRequest("GET", "http://local/status", nil))
		var st llm.Status
		if json.Unmarshal(rec.Body.Bytes(), &st) == nil && st.State == llm.Inactive {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if disconnected.Load() {
		t.Fatal("inactive disconnected link before hub sent POST /finished")
	}
	// Pre-stream chat must return 503 with Sparequeue-Reason: stopped.
	chatRec := httptest.NewRecorder()
	p.ServeHTTP(chatRec, httptest.NewRequest("POST", "http://local/v1/chat/completions", strings.NewReader("{}")))
	if chatRec.Code != http.StatusServiceUnavailable || chatRec.Header().Get("Sparequeue-Reason") != string(llm.ReasonStopped) {
		t.Fatalf("chat during stop: code=%d reason=%q", chatRec.Code, chatRec.Header().Get("Sparequeue-Reason"))
	}
	// Hub sends POST /finished -> inactive finishes promptly (< 500ms, not 2s).
	start := time.Now()
	finReq := httptest.NewRequest("POST", "http://local/finished", nil)
	finReq.Header.Set("Sparequeue-Job", "job-1")
	finReq.Header.Set("Sparequeue-Outcome", history.OutcomeInterrupted)
	p.ServeHTTP(httptest.NewRecorder(), finReq)
	select {
	case <-inactDone:
		if time.Since(start) > 500*time.Millisecond {
			t.Fatalf("inactive took too long after /finished: %v", time.Since(start))
		}
	case <-time.After(time.Second):
		t.Fatal("inactive did not complete after POST /finished")
	}

	// Case 2: no job running -> inactive returns immediately without waiting.
	p2 := newProxy("m1", 1)
	p2.set(llm.Available, "")
	linkDone2 := make(chan struct{})
	c2 := &control{
		ctx:        t.Context(),
		proxy:      p2,
		disconnect: func() { close(linkDone2) },
		linkDone:   linkDone2,
	}
	t0 := time.Now()
	c2.lockChange()
	c2.inactive()
	c2.mu.Unlock()
	if time.Since(t0) > 300*time.Millisecond {
		t.Fatalf("idle inactive waited %v", time.Since(t0))
	}
}

func TestLinkLossSignalsIdleUnload(t *testing.T) {
	p := newProxy("m1", 1)
	cy := &cycle{released: make(chan struct{}, 1)}
	p.cycle.Store(cy)
	p.jobs["job-1"] = history.WorkerJob{Name: "job-1", Model: "m1", Started: time.Now().UTC()}
	p.clearJobs()
	select {
	case <-cy.released:
	default:
		t.Fatal("clearJobs did not signal cycle.released on link loss")
	}
}

func TestInactiveCancelsAndWaitsForSetupTest(t *testing.T) {
	testCtx, testCancel := context.WithCancel(t.Context())
	testDone := make(chan struct{})
	cleaned := atomic.Bool{}
	go func() {
		<-testCtx.Done()
		time.Sleep(40 * time.Millisecond)
		cleaned.Store(true)
		close(testDone)
	}()
	// Inject running setup test state directly on control.
	c := &control{
		ctx:         t.Context(),
		cancelSetup: testCancel,
		setupDone:   testDone,
		setup:       &setup.Progress{Active: true, Phase: "testing", Detail: "Loading model"},
	}
	c.lockChange()
	c.inactive()
	c.mu.Unlock()
	if testCtx.Err() == nil {
		t.Fatal("inactive did not cancel running setup test")
	}
	if !cleaned.Load() {
		t.Fatal("inactive returned before setup test cleanup finished")
	}
}

func TestRemoveModelDoesNotHoldMutexAndHonorsCancel(t *testing.T) {
	dir := t.TempDir()
	dlDir := filepath.Join(dir, ".sparequeue-downloads")
	if err := os.MkdirAll(dlDir, 0o700); err != nil {
		t.Fatal(err)
	}
	data := []byte("GGUF-fake-model-content")
	modelPath := filepath.Join(dir, "big.gguf")
	if err := os.WriteFile(modelPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := fmt.Sprintf("%x", sha256.Sum256(data))
	receipt := fmt.Sprintf(`{"name":"big.gguf","size":%d,"sha256":%q}`, len(data), sum)
	if err := os.WriteFile(filepath.Join(dlDir, "big.gguf.receipt"), []byte(receipt), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &control{
		ctx: t.Context(),
		worker: Worker{
			Paths:  config.Paths{State: dir, Config: filepath.Join(dir, "config.json")},
			Config: config.Worker{ModelFolder: dir},
		},
	}
	// Pre-cancelled request context must prevent deletion (timed-out removal cannot complete later).
	cancelledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	c.lockChange()
	_, err := c.action(cancelledCtx, "/models/remove", func(v any) error {
		v.(*struct{ Name string }).Name = "big"
		return nil
	})
	c.mu.Unlock()
	if err == nil {
		t.Fatal("removeModel succeeded with cancelled context")
	}
	if _, statErr := os.Stat(modelPath); statErr != nil {
		t.Fatalf("cancelled removeModel still deleted %s: %v", modelPath, statErr)
	}
}

func TestRunningTestAppliesUpdatedPowerSettings(t *testing.T) {
	p := policy{PowerState: PowerState{Settings: config.Power{OnBattery: "continue", StartOnBattery: "yes", OnPower: "resume", MinBattery: 40, AskSeconds: 60}}}
	now := time.Now()
	p.start(now, Supply{HasBattery: true, OnBattery: true, Percent: 75}, false)
	if p.reason() != "" {
		t.Fatalf("initial reason=%q", p.reason())
	}
	next := p.Settings
	next.MinBattery = 85
	p.applySettings(now.Add(time.Second), next, false)
	if p.reason() == "" {
		t.Fatal("raising min_battery did not stop running test policy")
	}
}

func TestSelectingActiveModelDoesNotStopWork(t *testing.T) {
	dir := t.TempDir()
	modelPath := filepath.Join(dir, "active.gguf")
	if err := os.WriteFile(modelPath, []byte("GGUF1234"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkDone := make(chan struct{})
	var disconnected atomic.Bool
	c := &control{
		ctx: t.Context(),
		worker: Worker{
			Paths:  config.Paths{State: dir, Config: filepath.Join(dir, "config.json")},
			Config: config.Worker{ModelFolder: dir, Model: modelPath},
		},
		proxy:      newProxy("active", 1),
		disconnect: func() { disconnected.Store(true); close(linkDone) },
		linkDone:   linkDone,
	}
	c.lockChange()
	err := c.selectModel("active")
	c.mu.Unlock()
	if err != nil {
		t.Fatalf("selectModel(active): %v", err)
	}
	if disconnected.Load() || c.proxy == nil {
		t.Fatal("selecting the already active model stopped current work")
	}
	// The same by path: sq model /path/active.gguf.
	c.proxy.jobs["job-1"] = history.WorkerJob{Name: "job-1", Model: "active", Started: time.Now().UTC()}
	if _, _, err := c.activateExistingModel(t.Context(), modelPath, c.worker.Paths, dir); err != nil {
		t.Fatal(err)
	}
	if disconnected.Load() || c.proxy == nil {
		t.Fatal("selecting the active model by path stopped its job")
	}
}

func TestOnBatteryPausePausesWorkerStartedOnBattery(t *testing.T) {
	c := control{ctx: t.Context(), observer: time.Now().Add(time.Hour)}
	c.worker.ReadPower = func(context.Context, bool) Supply { return battery }
	c.worker.Paths.Config = filepath.Join(t.TempDir(), "config.json")
	c.worker.Config = DefaultConfig(config.Paths{State: t.TempDir()})
	c.power.Settings = config.Power{OnBattery: "continue", StartOnBattery: "yes", OnPower: "resume", MinBattery: 40, AskSeconds: 60}
	c.power.start(time.Now(), battery, true)
	if c.power.reason() != "" {
		t.Fatalf("expected active on battery with start_on_battery=yes, got %q", c.power.reason())
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	err := c.change("/power", func(v any) error {
		ps := v.(*config.Power)
		ps.OnBattery = "pause"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if c.power.reason() == "" {
		t.Fatal("changing on_battery=pause did not pause worker that started on battery")
	}
}
