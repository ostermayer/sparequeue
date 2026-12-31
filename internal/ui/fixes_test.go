package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/kind"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/session"
	"github.com/ostermayer/sparequeue/internal/watch"
)

func TestScrollIsClampedAtEnd(t *testing.T) {
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
	st := demoHubState(now, false)
	st.Width, st.Height = 80, 24
	st.View = ViewHelp
	src := &fakeSource{snap: st.Snapshot}
	for range 50 {
		st.Handle(t.Context(), KeyDown, src)
	}
	atBottom := st.Scroll
	st.Handle(t.Context(), KeyUp, src)
	if st.Scroll != max(atBottom-1, 0) {
		t.Fatalf("scroll did not move up immediately: bottom=%d now=%d", atBottom, st.Scroll)
	}
}

func TestStaleTextMarkIsRejected(t *testing.T) {
	store, err := queue.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	task, _ := kind.Load("", "task")
	_ = store.Add(t.Context(), queue.New{Name: "t", Kind: task, Brief: []byte("go")})
	// Finish session 1, retry, finish session 2.
	for _, txt := range []string{"first", "second"} {
		c, err := store.ClaimNext("m")
		if err != nil || c == nil {
			t.Fatalf("claim: %v %v", c, err)
		}
		_ = c.Log.Append(session.Event{Answer: &session.Answer{Message: llm.Message{
			Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "1", Type: "function", Function: llm.Function{Name: "finish", Arguments: "{}"}}},
		}, Tokens: 1}})
		_ = c.Log.Append(session.Event{Result: &session.Result{CallID: "1", Text: "ok", Finish: &session.Finish{Text: txt}}})
		_ = c.Log.Append(session.Event{End: &session.End{}})
		_, _ = c.SettleOutcome(queue.Outcome{MaxRetries: 3})
		_ = c.Close()
		if txt == "first" {
			_ = store.Retry("t")
		}
	}
	local := Local{Store: store}
	// UI still showing session 1 tries to mark it: must be rejected as stale.
	st := State{
		View: ViewJob, OpenedJob: "t",
		Snapshot: watch.Snapshot{
			Role: watch.Hub,
			Jobs: []queue.Job{{Name: "t", Kind: "task", Phase: queue.Done, Sessions: []queue.Session{
				{Number: 1, Model: "m", Text: "first", Verdict: queue.Unchecked},
			}}},
		},
	}
	_, refresh := st.Handle(t.Context(), KeyGood, local)
	if !refresh || !strings.Contains(st.Notice, "newer text") {
		t.Fatalf("expected stale rejection + refresh, got refresh=%t notice=%q", refresh, st.Notice)
	}
	// Confirm session 2 was NOT graded.
	job, _ := store.Get("t")
	if job.Sessions[1].Verdict != queue.Unchecked {
		t.Fatalf("unseen session 2 was graded: %+v", job.Sessions[1])
	}
}

func TestCleanReviewShowsZeroFindingsAndCheckedPlaces(t *testing.T) {
	st := State{
		View: ViewJob, OpenedJob: "clean",
		Snapshot: watch.Snapshot{
			Role: watch.Hub, Running: true,
			Jobs: []queue.Job{{
				Name: "clean", Kind: "review", Phase: queue.Done,
				Sessions: []queue.Session{{
					Number: 1, Model: "model-a", Ended: true,
					Checked: []session.Place{{File: "main.go", Notes: "checked error returns"}},
				}},
			}},
		},
	}
	plain := strings.Join(Render(st, 80, 24), "\n")
	for _, want := range []string{"0 findings", "main.go: checked error returns"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("missing %q in clean review:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "No result yet.") {
		t.Fatalf("clean review still says No result yet")
	}
}

func TestQueueStaysVisibleWithManyMachinesAndRightModelAndIndent(t *testing.T) {
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
	var machines []watch.Machine
	for i := range 20 {
		machines = append(machines, watch.Machine{Name: fmt.Sprintf("worker-%02d", i+1), Model: "m", State: llm.Ready})
	}
	st := State{
		Now: now,
		Snapshot: watch.Snapshot{
			Role: watch.Hub, Running: true,
			Machines: machines,
			Jobs: []queue.Job{{
				Name: "visible-job", Kind: "review", Phase: queue.Done,
				Sessions: []queue.Session{
					{Number: 1, Model: "model-a", Ended: true, Last: now},
					{Number: 2, Model: "model-b", Ended: false, Last: now.Add(-time.Minute)},
				},
			}},
			Models: []queue.Count{
				{Model: "m1", Jobs: 1}, {Model: "m2", Jobs: 1}, {Model: "m3", Jobs: 1},
			},
		},
	}
	lines := Render(st, 80, 24)
	assertLinesFit(t, lines, 80, 24, false)
	plain := strings.Join(lines, "\n")
	if !strings.Contains(plain, "visible-job") || !strings.Contains(plain, "model-a") {
		t.Fatalf("queue disappeared or wrong model shown:\n%s", plain)
	}

	// Preserve code indentation in Evidence and Text.
	st.View, st.OpenedJob = ViewJob, "indent"
	st.Snapshot.Jobs = []queue.Job{{
		Name: "indent", Kind: "task", Phase: queue.Done,
		Sessions: []queue.Session{{Number: 1, Model: "m", Ended: true, Text: "func f() {\n    return 1\n}"}},
	}}
	jobPlain := strings.Join(Render(st, 80, 24), "\n")
	if !strings.Contains(jobPlain, "    return 1") {
		t.Fatalf("code indentation stripped:\n%s", jobPlain)
	}
}

func TestWorkerDetailsInactiveUsesModelFolderAndMissing(t *testing.T) {
	root := t.TempDir()
	paths := config.Paths{
		State: filepath.Join(root, "state"),
		Run:   filepath.Join(root, "run"),
	}
	modelDir := filepath.Join(paths.State, "models")
	if err := os.MkdirAll(modelDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modelDir, "small-4b.gguf"), []byte("tiny"), 0o600); err != nil {
		t.Fatal(err)
	}
	huge, err := os.Create(filepath.Join(modelDir, "huge-999b.gguf"))
	if err != nil {
		t.Fatal(err)
	}
	if err := huge.Truncate(1024 << 30); err != nil { // 1 TiB sparse file: must not fit
		huge.Close()
		t.Fatal(err)
	}
	huge.Close()

	ps, err := pool.Open(paths.State)
	if err != nil {
		t.Fatal(err)
	}
	wantJoined := pool.Joined{
		HubAddress:     "10.0.0.5:7429",
		HubFingerprint: strings.Repeat("b", 64),
		WorkerName:     "worker-9",
	}
	if err := ps.SaveJoined(wantJoined); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{Worker: &config.Worker{
		Name:        "local-name",
		ModelFolder: modelDir,
		LlamaFolder: filepath.Join(paths.State, "llama"),
	}}
	local := Local{
		Watch: &watch.Source{Config: cfg, Paths: paths},
		Paths: paths,
	}
	d := local.WorkerDetails(t.Context())
	if d.Phase != "inactive" {
		t.Fatalf("phase=%q, want inactive", d.Phase)
	}
	if len(d.Models) != 2 {
		t.Fatalf("models=%+v, want 2 models from ModelFolder", d.Models)
	}
	var sawSmall, sawHuge bool
	for _, m := range d.Models {
		if m.Name == "small-4b" {
			sawSmall = true
			if !m.Fits {
				t.Errorf("small-4b should fit: %+v", m)
			}
		}
		if m.Name == "huge-999b" {
			sawHuge = true
			if m.Fits {
				t.Errorf("huge-999b should not fit: %+v", m)
			}
		}
	}
	if !sawSmall || !sawHuge {
		t.Fatalf("missing expected models: %+v", d.Models)
	}
	if len(d.Missing) == 0 {
		t.Fatalf("expected missing setup steps when llama-server and model selection are absent")
	}
	if !d.Pool.Joined || d.Pool.WorkerName != wantJoined.WorkerName || d.Pool.HubAddress != wantJoined.HubAddress {
		t.Fatalf("pool=%+v, want %+v", d.Pool, wantJoined)
	}
}
