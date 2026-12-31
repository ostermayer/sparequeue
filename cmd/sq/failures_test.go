package main

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/kind"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/watch"
)

func TestFailureCLIRetryWaitShowAndStatus(t *testing.T) {
	// Parse retry --on / --model and workers resume.
	if c, err := parse([]string{"retry", "job-1", "--on", "worker-2", "--model", "qwen-14b"}); err != nil || c.name != "job-1" || c.workerName != "worker-2" || c.model != "qwen-14b" {
		t.Fatalf("parse retry: %+v err=%v", c, err)
	}
	if c, err := parse([]string{"workers", "resume", "worker-1"}); err != nil || c.sub != "resume" || c.name != "worker-1" {
		t.Fatalf("parse workers resume: %+v err=%v", c, err)
	}

	home, err := os.MkdirTemp("", "sq-fcli-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "cfg"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(home, "run"))

	paths, err := config.DefaultPaths()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.Run, 0o700); err != nil {
		t.Fatal(err)
	}
	hubLn, err := transport.Listen(hub.ControlSocket(paths))
	if err != nil {
		t.Fatal(err)
	}
	defer hubLn.Close()
	go func() {
		_ = transport.Serve(t.Context(), hubLn, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/status" {
				_, _ = w.Write([]byte(`[{"name":"worker-2","model":"m2","state":"available"}]`))
				return
			}
			if r.URL.Path == "/paused" {
				_, _ = w.Write([]byte(`false`))
				return
			}
			if r.URL.Path == "/network" {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			http.NotFound(w, r)
		}))
	}()
	cfg, err := addRole(paths, "hub")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Hub.Workers = []config.Machine{{Name: "worker-2"}}
	if err := files.WriteJSON(paths.Config, cfg); err != nil {
		t.Fatal(err)
	}
	store, err := queue.Open(paths.State)
	if err != nil {
		t.Fatal(err)
	}
	task, _ := kind.Load("", "task")
	if err := store.Add(t.Context(), queue.New{Name: "fail-job", Kind: task, Brief: []byte("check")}); err != nil {
		t.Fatal(err)
	}

	// Simulate one retry status followed by permanent failure while `sq wait` is waiting.
	c1, err := store.ClaimNextWith(queue.ClaimOptions{Worker: "worker-1", Model: "m1"})
	if err != nil || c1 == nil {
		t.Fatalf("claim 1: %v %v", c1, err)
	}
	if _, err := c1.SettleOutcome(queue.Outcome{
		Worker: "worker-1", Model: "m1", Code: llm.ReasonCutOff, Detail: "length",
		MaxRetries: 3, EligibleWorkers: 1, Diagnosis: "cut off", NextStep: "retry",
	}); err != nil {
		t.Fatal(err)
	}
	_ = c1.Close()

	var stdout bytes.Buffer
	stderr := &lockedBuffer{}
	done := make(chan int, 1)
	go func() {
		done <- run(t.Context(), []string{"wait", "fail-job"}, &stdout, stderr)
	}()

	waitDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(waitDeadline) && !strings.Contains(stderr.String(), "Trying again on worker-1 (1 of 3)") {
		time.Sleep(10 * time.Millisecond)
	}
	c2, err := store.ClaimNextWith(queue.ClaimOptions{Worker: "worker-1", Model: "m1"})
	if err != nil || c2 == nil {
		t.Fatalf("claim 2: %v %v", c2, err)
	}
	if _, err := c2.SettleOutcome(queue.Outcome{
		Worker: "worker-1", Model: "m1", Code: llm.ReasonLimitReached, Detail: "steps limit",
		MaxRetries: 3, EligibleWorkers: 1, ForceFail: true,
		Diagnosis: "Job fail-job reached a limit.", NextStep: "Check sq show fail-job.",
	}); err != nil {
		t.Fatal(err)
	}
	_ = c2.Close()

	var code int
	select {
	case code = <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("sq wait did not exit after failure (stderr=%q)", stderr.String())
	}
	if code != 3 {
		t.Fatalf("sq wait on failed job returned exit code %d, want 3 (out=%s err=%s)", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "Trying again on worker-1 (1 of 3)") {
		t.Fatalf("sq wait did not print retry status to stderr: %q", stderr.String())
	}
	if !strings.Contains(stdout.String(), "Incomplete — job failed") || !strings.Contains(stdout.String(), "cut_off") {
		t.Fatalf("sq wait output missing tries/incomplete marker:\n%s", stdout.String())
	}

	// sq status shows Problem on first line while failed job is unopened.
	var statusOut bytes.Buffer
	if sc := run(t.Context(), []string{"status"}, &statusOut, &statusOut); sc != 0 || !strings.HasPrefix(statusOut.String(), "Problem:") {
		t.Fatalf("sq status missing Problem first line: code=%d out=%s", sc, statusOut.String())
	}

	// Opening with sq show marks it seen and clears Attention Problem.
	var showOut bytes.Buffer
	if sc := run(t.Context(), []string{"show", "fail-job"}, &showOut, &showOut); sc != 0 || !strings.Contains(showOut.String(), "Tries") {
		t.Fatalf("sq show failed: code=%d out=%s", sc, showOut.String())
	}
	jobs, _ := store.List()
	if att := watch.ComputeAttention(jobs, nil, paths.State, time.Now()); att != nil && att.Problem {
		t.Fatalf("Attention Problem did not clear after opening failed job: %+v", att)
	}

	// sq retry --on --model puts it back in queue with worker & model overrides.
	var retryOut bytes.Buffer
	if rc := run(t.Context(), []string{"retry", "fail-job", "--on", "worker-2", "--model", "m2"}, &retryOut, &retryOut); rc != 0 {
		t.Fatalf("sq retry failed: code=%d out=%s", rc, retryOut.String())
	}
	retried, err := store.Get("fail-job")
	if err != nil || retried.Phase != queue.Waiting || retried.PinnedWorker != "worker-2" || retried.Wanted != "m2" {
		t.Fatalf("unexpected retried job: %+v err=%v", retried, err)
	}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
