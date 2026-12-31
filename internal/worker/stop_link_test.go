package worker

import (
	"context"
	"io"
	"os/exec"
	"runtime"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/history"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/transport"
)

// A stop must keep the link until the hub has read the reason. Otherwise the hub counts a lost worker.
func TestStopTellsTheHubItsReason(t *testing.T) {
	if _, err := exec.LookPath("bwrap"); runtime.GOOS == "linux" && err != nil {
		t.Skip("needs bwrap")
	}
	dir, llamaDir, modelPath, paths := setupControlTestEnv(t)
	paths.Run = t.TempDir()
	ctx, stop := context.WithCancel(t.Context())
	c := &control{ctx: ctx, stop: stop, worker: Worker{
		Paths: paths, Home: dir, Out: io.Discard,
		Config:    config.Worker{Name: "w1", LlamaFolder: llamaDir, ModelFolder: dir, Model: modelPath, Slots: 1, Context: 4096},
		ReadPower: func(context.Context, bool) Supply { return Supply{} },
	}}
	c.lockChange()
	err := c.available(false)
	link, p := c.linkDone, c.proxy
	c.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	socket := HubSocket(paths, "w1")
	ask := func() (st llm.Status, err error) {
		err = transport.Ask(t.Context(), socket, "GET", "/status", &st)
		return st, err
	}
	for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		// The test server cannot run a model. Wait for that failure, because it clears the jobs.
		st, err := ask()
		if err == nil && st.State == llm.Problem {
			break
		} else if time.Since(start) > 10*time.Second {
			t.Fatal(st, err)
		}
	}
	p.jobsMu.Lock()
	p.jobs["job-1"] = history.WorkerJob{Name: "job-1", Model: "m", Started: time.Now().UTC()}
	p.jobsMu.Unlock()
	stop() // sq stop, Ctrl-C and a service manager all end this context
	select {
	case <-link:
		t.Fatal("the link ended before the hub could ask for the reason")
	case <-time.After(100 * time.Millisecond):
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		c.lockChange()
		c.inactive()
		c.mu.Unlock()
	}()
	for start := time.Now(); ; time.Sleep(5 * time.Millisecond) {
		st, err := ask()
		if err == nil && st.State == llm.Inactive && st.Reason == llm.ReasonStopped {
			break
		}
		if err != nil || time.Since(start) > 2*time.Second {
			t.Fatalf("the hub cannot see the stop: %+v, %v", st, err)
		}
	}
	<-ended
	c.lockChange()
	defer c.mu.Unlock()
	if err := c.available(false); err == nil || c.proxy != nil {
		t.Fatalf("a stopping worker started again: %v", err)
	}
}
