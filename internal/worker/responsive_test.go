package worker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/llm"
)

func TestPowerReadCoalesced(t *testing.T) {
	c := control{ctx: t.Context()}
	var reads atomic.Int32
	c.worker.ReadPower = func(context.Context, bool) Supply {
		if !c.mu.TryLock() {
			t.Error("control locked during power query")
		} else {
			c.mu.Unlock()
		}
		reads.Add(1)
		return mains
	}
	c.sample()
	c.sample()
	if reads.Load() != 1 {
		t.Errorf("got %d readings", reads.Load())
	}
}

func TestStatusDuringDisconnect(t *testing.T) {
	c := control{ctx: t.Context(), proxy: newProxy("one", 1), disconnect: func() {}, linkDone: make(chan struct{})}
	started := make(chan struct{})
	c.disconnect = func() { close(started) }
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/inactive", nil))
	}()
	<-started
	defer func() { close(c.linkDone); <-done }()
	got := make(chan int, 1)
	go func() {
		out := httptest.NewRecorder()
		c.ServeHTTP(out, httptest.NewRequest("GET", "/status", nil))
		got <- out.Code
	}()
	select {
	case code := <-got:
		if code != 200 {
			t.Error(code)
		}
	case <-time.After(500 * time.Millisecond):
		t.Error("status waited for teardown")
	}
}

type checkWriter struct {
	*httptest.ResponseRecorder
	control  *control
	t        *testing.T
	deadline bool
}

func (w *checkWriter) SetWriteDeadline(at time.Time) error {
	w.deadline = at.After(time.Now())
	return nil
}
func (w *checkWriter) Write(body []byte) (int, error) {
	if !w.control.mu.TryLock() {
		w.t.Error("control locked during response")
	} else {
		w.control.mu.Unlock()
	}
	if !w.deadline {
		w.t.Error("no write deadline")
	}
	return len(body), nil
}
func TestControlWritesUnlocked(t *testing.T) {
	c := control{ctx: t.Context()}
	w := &checkWriter{ResponseRecorder: httptest.NewRecorder(), control: &c, t: t}
	c.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/observe", nil))
}

func TestSelectedModelSteps(t *testing.T) {
	d := t.TempDir()
	cfg := config.Worker{ModelFolder: d, LlamaFolder: d}
	write := func(name string) {
		if err := os.WriteFile(filepath.Join(d, name), []byte("x"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write("llama-server")
	write("pair-00001-of-00002.gguf")
	write("ok.gguf")
	for _, name := range []string{"pair-00001-of-00002.gguf", "pair-00002-of-00002.gguf", "deleted.gguf", "bad\nfile.gguf"} {
		cfg.Model = filepath.Join(d, name)
		if name == "pair-00002-of-00002.gguf" {
			if err := os.Symlink(filepath.Join(d, "ok.gguf"), cfg.Model); err != nil {
				t.Fatal(err)
			}
		}
		got := strings.Join(missing(cfg, ""), " ")
		if !strings.Contains(got, "Select a model") {
			t.Errorf("%q: %s", name, got)
		}
	}
}

func TestOfflinePhaseMatchesNotice(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	c := control{ctx: t.Context(), proxy: newProxy("local", 1)}
	c.proxy.offline.Store(true)
	for _, state := range []llm.MachineState{llm.Paused, llm.Loading, llm.Available} {
		c.proxy.set(state, "")
		c.events()
		if c.lastPhase != c.status().Phase {
			t.Error(state, c.lastPhase)
		}
	}
}

func TestInternalBatteryLine(t *testing.T) {
	got := macSupply("Now drawing from 'Battery Power'\n UPS 99%\n -InternalBattery-0 24%; discharging", false)
	if got.Percent != 24 {
		t.Fatal(got)
	}
}

func TestResumeUntilSupplyChange(t *testing.T) {
	c := control{ctx: t.Context()}
	c.worker.ReadPower = func(context.Context, bool) Supply { return battery }
	c.power.Settings.Complete()
	c.power.Settings.StartOnBattery = "no"
	c.power.Settings.OnBattery = "pause"
	c.power.start(time.Now(), battery, true)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.change("/resume", nil); err != nil || c.power.reason() != "" {
		t.Fatal(err, c.power.reason())
	}
	c.power.sample(time.Now(), battery, true)
	if c.power.reason() != "" {
		t.Fatal(c.power.reason())
	}
	c.power.sample(time.Now(), Supply{true, true, 40}, true)
	if c.power.reason() != "low battery" {
		t.Fatal(c.power.reason())
	}
}
