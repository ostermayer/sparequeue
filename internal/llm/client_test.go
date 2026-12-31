package llm_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/fake"
	"github.com/ostermayer/sparequeue/internal/llm"
)

func ask(t *testing.T, reply fake.Reply) (llm.Answer, error) {
	t.Helper()
	server := httptest.NewServer(&fake.Server{Script: fake.Steps(reply)})
	t.Cleanup(server.Close)
	return client(server).Answer(t.Context(), []llm.Message{{Role: llm.User, Content: "go"}}, nil)
}

func client(server *httptest.Server) *llm.Client {
	target, _ := url.Parse(server.URL)
	transport := &http.Transport{Proxy: http.ProxyURL(target)} // every request goes to the test server
	return &llm.Client{HTTP: &http.Client{Transport: transport}, MaxAnswer: 10_000, Idle: 300 * time.Millisecond}
}

func TestAnswerJoinsThePieces(t *testing.T) {
	answer, err := ask(t, fake.Reply{Text: "hello", Calls: []llm.Function{
		{Name: "read", Arguments: `{"path": "a", "limit": 5}`}, {Name: "ls", Arguments: `{}`},
	}})
	if err != nil {
		t.Fatal(err)
	}
	calls := answer.Message.ToolCalls
	if answer.Message.Content != "hello" || len(calls) != 2 || calls[0].Function.Arguments != `{"limit":5,"path":"a"}` || calls[1].Function.Name != "ls" {
		t.Errorf("%+v", answer)
	}
	if answer.Usage.Completion != 20 {
		t.Errorf("usage %+v", answer.Usage)
	}
}

func TestWrongCallsBecomeValidJSON(t *testing.T) {
	answer, err := ask(t, fake.Reply{Calls: []llm.Function{{Name: "read", Arguments: `{"path": `}, {Name: "bad name\x1b", Arguments: `null`}}})
	if err != nil {
		t.Fatal(err)
	}
	calls := answer.Message.ToolCalls
	if calls[0].Function.Arguments != `{"invalid_json":"{\"path\": "}` || calls[1].Function.Name != "unknown" {
		t.Errorf("%+v", calls)
	}
}

func TestLimitsAndErrors(t *testing.T) {
	line := func(size int) string {
		return `data: {"choices":[{"delta":{"content":"` + strings.Repeat("x", size) + "\"}}]}\n\n"
	}
	for name, test := range map[string]struct {
		reply fake.Reply
		want  error
	}{
		"endless":      {fake.Reply{Endless: true}, llm.ErrTooLong},
		"one huge":     {fake.Reply{Raw: line(1 << 20)}, llm.ErrTooLong},
		"hang":         {fake.Reply{Hang: true}, llm.ErrIdle},
		"context full": {fake.Reply{Status: 400}, llm.ErrContextFull},
		"broken":       {fake.Reply{Break: true}, nil},
		"wrong event":  {fake.Reply{Raw: "data: {x\n\n"}, nil},
		"empty events": {fake.Reply{Raw: strings.Repeat("data: {}\n\n", 1000)}, nil},
		"error event":  {fake.Reply{Raw: "data: {\"error\":{\"message\":\"\x1b[31mbad\"}}\n\n"}, nil},
	} {
		_, err := ask(t, test.reply)
		if err == nil || (test.want != nil && !errors.Is(err, test.want)) || strings.Contains(err.Error(), "\x1b") {
			t.Errorf("%s: %v, want %v", name, err, test.want)
		}
	}
}

func TestAStopIsNotAnIdleModel(t *testing.T) {
	server := httptest.NewServer(&fake.Server{Script: fake.Steps(fake.Reply{Hang: true})})
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(50*time.Millisecond, cancel)
	if _, err := client(server).Answer(ctx, nil, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
}

func TestStatusIsChecked(t *testing.T) {
	for body, good := range map[string]bool{
		`{"model":"m","state":"ready"}`:                                true,
		`{"model":"m","state":"paused"}`:                               true,
		`{"model":"m","state":"problem"}`:                              true,
		`{"model":"m","state":"available"}`:                            true,
		`{"model":"m","state":"loading"}`:                              true,
		`{"model":"m","state":"inactive"}`:                             true,
		`{"model":"m","state":"gone"}`:                                 false,
		`{"model":"","state":"ready"}`:                                 false,
		`{"model":"` + strings.Repeat("m", 300) + `","state":"ready"}`: false,
		strings.Repeat(" ", 1<<20) + `{}`:                              false,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
		_, err := client(server).Status(t.Context())
		server.Close()
		if (err == nil) != good {
			t.Errorf("%.60s: %v", body, err)
		}
	}
}

func TestDishonestUsageStreamFloodAndBusySentinels(t *testing.T) {
	// completion_tokens: 1 must not bypass bytes/4 token floor.
	body := `data: {"choices":[{"delta":{"content":"` + strings.Repeat("a", 400) + `"},"finish_reason":"stop"}]}` + "\n" +
		`data: {"choices":[],"usage":{"completion_tokens":1}}` + "\n" +
		"data: [DONE]\n"
	ans, err := ask(t, fake.Reply{Raw: body})
	if err != nil {
		t.Fatal(err)
	}
	if ans.Usage.Completion < 100 {
		t.Fatalf("dishonest token count trusted: %d", ans.Usage.Completion)
	}
	// Non-content SSE comment flood hits ErrTooLong.
	flood := strings.Repeat(": keepalive\n", 10_000) + "data: [DONE]\n"
	if _, err := ask(t, fake.Reply{Raw: flood}); !errors.Is(err, llm.ErrTooLong) {
		t.Fatalf("SSE comment flood: got %v, want ErrTooLong", err)
	}
	// 503 and 409 map to ErrBusy and ErrModelChanged.
	for code, want := range map[int]error{503: llm.ErrBusy, 409: llm.ErrModelChanged} {
		if _, err := ask(t, fake.Reply{Status: code}); !errors.Is(err, want) {
			t.Fatalf("status %d: got %v, want %v", code, err, want)
		}
	}
}
