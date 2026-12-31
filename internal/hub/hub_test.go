package hub

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/fake"
	"github.com/ostermayer/sparequeue/internal/kind"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/worker"
)

var (
	read   = fake.Call("read", map[string]any{"path": "main.go"})
	report = fake.Call("report_finding", map[string]any{"severity": "low", "title": "t", "file": "main.go", "line": 1, "details": "d", "evidence": "e", "suggestion": "s"})
	finish = fake.Call("finish", map[string]any{"checked": []any{map[string]any{"file": "main.go", "notes": "n"}}})
	hang   = fake.Reply{Hang: true}
)

var review, _ = kind.Load("", "review")

func testHub(t *testing.T, jobs ...string) *Hub {
	t.Helper()
	base, err := os.MkdirTemp("", "h")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	repo := filepath.Join(base, "repo")
	_ = os.Mkdir(repo, 0o700)
	_ = os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\n"), 0o600)
	for _, arguments := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.org", "-c", "commit.gpgsign=false", "commit", "-qm", "one"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, arguments...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	paths := config.Paths{State: filepath.Join(base, "state"), Run: filepath.Join(base, "run")}
	store, err := queue.Open(paths.State)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range jobs {
		if err := store.Add(t.Context(), queue.New{Name: name, Kind: review, Repo: repo, Revision: "HEAD", Brief: []byte("Find bugs.")}); err != nil {
			t.Fatal(err)
		}
	}
	limits := config.Limits{Attempts: 3, Steps: 50, Repeats: 5, Tokens: 10_000, AnswerKiB: 64, IdleMinutes: 1, MinReads: 1}
	return &Hub{
		Config: config.Hub{Workers: []config.Machine{{Name: "worker-1", Slots: 1}, {Name: "worker-2", Slots: 1}}, Limits: limits},
		Paths:  paths, Store: store, Out: io.Discard, Poll: 10 * time.Millisecond, Rest: 10 * time.Millisecond,
		Notify: func(context.Context, string) {},
	}
}

// connect puts a fake worker on the socket of a name, until the returned function cuts it.
func connect(t *testing.T, hub *Hub, name, model string, script fake.Script) (cut func()) {
	t.Helper()
	listener, err := transport.Listen(worker.HubSocket(hub.Paths, name))
	if err != nil {
		t.Fatal(err)
	}
	chat := &fake.Server{Script: script}
	ctx, cancel := context.WithCancel(context.Background())
	go transport.Serve(ctx, listener, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status" {
			fmt.Fprintf(w, `{"model":%q,"state":"ready"}`, model)
			return
		}
		chat.ServeHTTP(w, r)
	}))
	t.Cleanup(cancel)
	return cancel
}

func run(t *testing.T, hub *Hub) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- hub.Run(ctx) }()
	stop = func() {
		cancel()
		if err := <-ended; err != nil {
			t.Error(err)
		}
		ended <- nil
	}
	t.Cleanup(stop)
	return stop
}

func waitFor(t *testing.T, what string, ready func() bool) {
	t.Helper()
	for range 1000 {
		if ready() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("it did not happen: %s", what)
}

func phase(hub *Hub, name string) func() bool {
	return func() bool { job, _ := hub.Store.Get(name); return job.Phase != queue.Waiting }
}

func get(t *testing.T, hub *Hub, name string) queue.Job {
	t.Helper()
	job, err := hub.Store.Get(name)
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func TestTwoWorkersWorkAtTheSameTime(t *testing.T) {
	hub := testHub(t, "one", "two")
	var active, maxActive atomic.Int64
	bothRunning := make(chan struct{})
	together := func(messages []llm.Message) fake.Reply {
		if fake.Answers(messages) == 0 { // prove both workers are active concurrently
			cur := active.Add(1)
			defer active.Add(-1)
			for {
				prev := maxActive.Load()
				if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
					break
				}
			}
			if cur >= 2 {
				select {
				case <-bothRunning:
				default:
					close(bothRunning)
				}
			}
			select {
			case <-bothRunning:
			case <-time.After(3 * time.Second):
			}
		}
		return fake.Steps(read, report, finish)(messages)
	}
	connect(t, hub, "worker-1", "model-a", together)
	connect(t, hub, "worker-2", "model-b", together)
	run(t, hub)
	waitFor(t, "both jobs end", func() bool { return phase(hub, "one")() && phase(hub, "two")() })
	waitFor(t, "board cleared", func() bool {
		machines, err := AskStatus(t.Context(), hub.Paths)
		return err == nil && len(machines) == 2 && len(machines[0].Jobs) == 0 && len(machines[1].Jobs) == 0
	})
	if maxActive.Load() < 2 {
		t.Fatalf("jobs did not run concurrently: maxActive=%d", maxActive.Load())
	}
	first, second := get(t, hub, "one"), get(t, hub, "two")
	if first.Phase != queue.Done || second.Phase != queue.Done || first.Sessions[0].Model == second.Sessions[0].Model {
		t.Errorf("%+v\n%+v", first, second)
	}
	machines, err := AskStatus(t.Context(), hub.Paths)
	if err != nil || len(machines) != 2 || machines[0].Model != "model-a" || len(machines[0].Jobs) != 0 {
		t.Errorf("%+v, %v", machines, err)
	}
}

func TestALostWorkerIsReplaced(t *testing.T) {
	for name, test := range map[string]struct {
		model    string
		pin      []string
		sessions int
	}{
		"by pinned same model":   {"model-a", []string{"model-a"}, 1},
		"by unpinned same model": {"model-a", nil, 2}, // unpinned worker cannot hijack another worker's session
		"by another model":       {"model-b", nil, 2},
	} {
		t.Run(name, func(t *testing.T) {
			hub := testHub(t, "one")
			hub.Config.Workers[1].Models = test.pin
			cut := connect(t, hub, "worker-1", "model-a", fake.Steps(read, report, hang))
			run(t, hub)
			waitFor(t, "a finding", func() bool {
				job, _ := hub.Store.Get("one")
				return len(job.Sessions) == 1 && len(job.Sessions[0].Findings) == 1
			})
			cut()
			waitFor(t, "the hub sees the loss", func() bool {
				machines, _ := AskStatus(t.Context(), hub.Paths)
				return len(machines) == 2 && machines[0].State == llm.Gone && len(machines[0].Jobs) == 0
			})
			connect(t, hub, "worker-2", test.model, fake.Steps(read, report, finish))
			waitFor(t, "the job ends", phase(hub, "one"))
			job := get(t, hub, "one")
			if job.Phase != queue.Done || len(job.Sessions) != test.sessions || len(job.Sessions[0].Findings) != 1 {
				t.Errorf("%+v", job)
			}
		})
	}
}

func TestARestartOfTheHubContinues(t *testing.T) {
	hub := testHub(t, "one")
	var restarted atomic.Bool
	connect(t, hub, "worker-1", "model-a", func(messages []llm.Message) fake.Reply {
		if fake.Answers(messages) == 2 && !restarted.Load() {
			return hang
		}
		return fake.Steps(read, report, finish)(messages)
	})
	stop := run(t, hub)
	waitFor(t, "a finding", func() bool {
		job, _ := hub.Store.Get("one")
		return len(job.Sessions) == 1 && len(job.Sessions[0].Findings) == 1
	})
	stop()
	if job := get(t, hub, "one"); job.Phase != queue.Waiting {
		t.Fatalf("after the stop: %+v", job)
	}
	restarted.Store(true)
	run(t, hub)
	waitFor(t, "the job ends", phase(hub, "one"))
	if job := get(t, hub, "one"); job.Phase != queue.Done || len(job.Sessions) != 1 || job.Sessions[0].Steps != 3 {
		t.Errorf("%+v", job)
	}
}

func TestAWorkerThatAlwaysFailsDoesNotRunForEver(t *testing.T) {
	hub := testHub(t, "one")
	connect(t, hub, "worker-1", "model-a", fake.Steps(fake.Reply{Break: true}))
	run(t, hub)
	waitFor(t, "the job ends", phase(hub, "one"))
	if job := get(t, hub, "one"); job.Phase != queue.Failed {
		t.Errorf("%+v", job)
	}
}

func TestOnlyOneHubRuns(t *testing.T) {
	hub := testHub(t)
	run(t, hub)
	waitFor(t, "the hub answers", func() bool { _, err := AskStatus(t.Context(), hub.Paths); return err == nil })
	if err := hub.Run(t.Context()); err == nil {
		t.Error("a second hub started")
	}
}

func TestHubWithoutWorkersWaitsForStop(t *testing.T) {
	h := testHub(t)
	h.Config.Workers = nil
	stop := run(t, h)
	waitFor(t, "empty board", func() bool { machines, err := AskStatus(t.Context(), h.Paths); return err == nil && len(machines) == 0 })
	stop()
	if _, err := os.Stat(ControlSocket(h.Paths)); !os.IsNotExist(err) {
		t.Errorf("socket after stop: %v", err)
	}
}
