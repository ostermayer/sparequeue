package work

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/fake"
	"github.com/ostermayer/sparequeue/internal/kind"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/session"
	"github.com/ostermayer/sparequeue/internal/tools"
)

var (
	read    = fake.Call("read", map[string]any{"path": "main.go"})
	finding = map[string]any{"severity": "high", "title": "wrong \x1b[31mtitle", "file": "main.go", "line": 2, "details": "d", "evidence": "e", "suggestion": "s"}
	report  = fake.Call("report_finding", finding)
	finish  = fake.Call("finish", map[string]any{"checked": []any{map[string]any{"file": "main.go", "notes": "all"}}})
)

var review, _ = kind.Load("", "review")

func with(field string, value any) fake.Reply {
	changed := map[string]any{field: value}
	for name, old := range finding {
		if name != field {
			changed[name] = old
		}
	}
	return fake.Call("report_finding", changed)
}

// testWork has a fake model behind a real UNIX socket.
func testWork(t *testing.T, script fake.Script) (*Work, string) {
	t.Helper()
	base := t.TempDir()
	folder := filepath.Join(base, "tree")
	_ = os.Mkdir(folder, 0o700)
	_ = os.WriteFile(filepath.Join(folder, "main.go"), []byte("package main\nfunc main() {}\n"), 0o600)
	_ = os.WriteFile(filepath.Join(base, "secret"), []byte("canary"), 0o600)
	_ = os.Symlink("../secret", filepath.Join(folder, "link"))
	tree, err := tools.Open(folder)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tree.Close() })
	path := filepath.Join(base, "1.jsonl")
	log, err := session.Create(path, "model-a")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Close() })
	limits := config.Limits{Steps: 20, Repeats: 4, Tokens: 5000, AnswerKiB: 64, MinReads: 1}
	client := &llm.Client{HTTP: serve(t, script), MaxAnswer: limits.AnswerBytes(), Idle: 300 * time.Millisecond}
	return &Work{Kind: review, Brief: "Find bugs.", Tree: tree, Log: log, Client: client, Limits: limits}, path
}

func serve(t *testing.T, script fake.Script) *http.Client {
	t.Helper()
	folder, err := os.MkdirTemp("", "s") // a short path for the socket
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(folder, "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: &fake.Server{Script: script}}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close(); os.RemoveAll(folder) })
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}}
}

// lastResult is what the model saw after its last call.
func lastResult(state *session.State) string { return state.Messages[len(state.Messages)-1].Content }

func TestAFullReview(t *testing.T) {
	work, path := testWork(t, fake.Steps(read, report, fake.Reply{Text: "I am done."}, finish))
	if err := work.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	state, err := session.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if state.End == nil || state.End.Reason != "" || len(state.Findings) != 1 || len(state.Finish.Checked) != 1 || state.Steps != 4 {
		t.Fatalf("%+v", state)
	}
	if got := state.Findings[0]; got.Title != "wrong [31mtitle" || got.Number != 1 || got.Line != 2 {
		t.Errorf("%+v", got)
	}
}

func TestTheModelLearnsWhyACallIsRefused(t *testing.T) {
	for name, test := range map[string]struct {
		reply fake.Reply
		want  string
	}{
		"missing file":     {with("file", "nope.go"), "nope.go does not exist"},
		"missing line":     {with("line", 3), "line 3 does not exist: main.go has 2 lines"},
		"line 0":           {with("line", 0), "line 0 does not exist"},
		"wrong severity":   {with("severity", "critical"), "severity must be"},
		"missing evidence": {with("evidence", ""), "must not be empty"},
		"no suggestion":    {with("suggestion", " "), "must not be empty"},
		"no title":         {with("title", " \x1b "), "must not be empty"},
		"outside file":     {with("file", "../secret"), "inside the repository"},
		"link outside":     {with("file", "link"), "file: "},
		"wrong type":       {with("line", "two"), "nothing was saved"},
		"wrong JSON":       {fake.Reply{Calls: []llm.Function{{Name: "report_finding", Arguments: `{"title": "x`}}}, "not saved"},
		"early finish":     {finish, "at least 1"},
		"unknown tool":     {fake.Call("bash", map[string]any{"command": "id"}), "no such tool"},
		"read up":          {fake.Call("read", map[string]any{"path": "../secret"}), "inside the repository"},
		"read a link":      {fake.Call("read", map[string]any{"path": "link"}), "Error: "},
		"read an absolute": {fake.Call("read", map[string]any{"path": "/etc/passwd"}), "inside the repository"},
	} {
		work, _ := testWork(t, fake.Steps(test.reply, fake.Reply{Break: true}))
		if err := work.Run(t.Context()); err == nil {
			t.Fatalf("%s: the broken answer gave no error", name)
		}
		state := work.Log.State()
		if got := lastResult(state); !strings.Contains(got, test.want) || strings.Contains(got, "canary") {
			t.Errorf("%s: the model saw %q", name, got)
		}
		if len(state.Findings) != 0 || state.Reads != 0 || state.Finish != nil {
			t.Errorf("%s: it counted: %+v", name, state)
		}
	}
}

func TestADuplicateIsRefused(t *testing.T) {
	work, _ := testWork(t, fake.Steps(report, report, fake.Reply{Break: true}))
	_ = work.Run(t.Context())
	if state := work.Log.State(); len(state.Findings) != 1 || !strings.Contains(lastResult(state), "already") {
		t.Errorf("%+v", state)
	}
}

func TestEachLimitEndsTheReviewAndKeepsTheFindings(t *testing.T) {
	count := 0
	different := func([]llm.Message) fake.Reply {
		count++
		return fake.Call("read", map[string]any{"path": "main.go", "limit": count})
	}
	for name, test := range map[string]struct {
		then   fake.Script
		change func(*config.Limits)
		want   string
	}{
		"repeats": {fake.Steps(read), nil, "same tool call more than 4 times"},
		"steps":   {different, nil, "20 steps"},
		"tokens":  {different, func(l *config.Limits) { l.Tokens = 100 }, "100 tokens"},
		"text":    {fake.Steps(fake.Reply{Text: "No."}), nil, "stopped using its tools"},
	} {
		work, _ := testWork(t, func(messages []llm.Message) fake.Reply {
			if fake.Answers(messages) == 0 {
				return report
			}
			return test.then(messages)
		})
		if test.change != nil {
			test.change(&work.Limits)
		}
		if err := work.Run(t.Context()); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		state := work.Log.State()
		if !strings.Contains(state.End.Reason, test.want) || len(state.Findings) != 1 {
			t.Errorf("%s: %q, %d findings", name, state.End.Reason, len(state.Findings))
		}
	}
	// Idle, too-long, and context-full after step 1 return an error without ending the session permanently.
	for name, tc := range map[string]struct {
		reply fake.Reply
		want  error
	}{
		"endless": {fake.Reply{Endless: true}, llm.ErrTooLong},
		"hang":    {fake.Reply{Hang: true}, llm.ErrIdle},
		"context": {fake.Reply{Status: 400}, llm.ErrContextFull},
	} {
		w, _ := testWork(t, func(messages []llm.Message) fake.Reply {
			if fake.Answers(messages) == 0 {
				return report
			}
			return tc.reply
		})
		err := w.Run(t.Context())
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: err=%v, want %v", name, err, tc.want)
		}
		if s := w.Log.State(); s.End != nil || len(s.Findings) != 1 {
			t.Errorf("%s: session ended or lost finding: end=%+v findings=%d", name, s.End, len(s.Findings))
		}
	}
}

func TestAStoppedReviewGoesOn(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stopped := false
	work, path := testWork(t, func(messages []llm.Message) fake.Reply {
		if fake.Answers(messages) == 2 && !stopped {
			stopped = true
			cancel()
			return fake.Reply{Hang: true}
		}
		return []fake.Reply{read, report, finish}[fake.Answers(messages)]
	})
	if err := work.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	work.Log.Close()
	log, err := session.Resume(path)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	work.Log = log
	if err := work.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if state := log.State(); state.Steps != 3 || len(state.Findings) != 1 || state.End.Reason != "" {
		t.Errorf("%+v", state)
	}
}
