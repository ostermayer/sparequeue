package work

import (
	"slices"
	"strings"
	"testing"

	"github.com/ostermayer/sparequeue/internal/fake"
	"github.com/ostermayer/sparequeue/internal/kind"
	"github.com/ostermayer/sparequeue/internal/llm"
)

func result(value any) fake.Reply { return fake.Call("finish", map[string]any{"result": value}) }

func textWork(t *testing.T, tools []string, script fake.Script) *Work {
	t.Helper()
	work, _ := testWork(t, script)
	work.Kind = kind.Kind{Name: "summarize", Instructions: "Summarize.", Tools: tools, Result: kind.Text}
	return work
}

func names(tools []llm.Tool) []string {
	var result []string
	for _, tool := range tools {
		result = append(result, tool.Function.Name)
	}
	return result
}

func TestATextIsTheWholeResult(t *testing.T) {
	work := textWork(t, []string{"read"}, fake.Steps(read, result(" \x1b]0;title\x07One\nfile. ")))
	if err := work.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if state := work.Log.State(); state.End.Reason != "" || state.Finish.Text != "]0;titleOne\nfile." {
		t.Errorf("%+v", state)
	}
}

func TestAKindLimitsTheTools(t *testing.T) {
	work := textWork(t, []string{"ls"}, fake.Steps(read, report, fake.Reply{Break: true}))
	if got := names(work.tools()); !slices.Equal(got, []string{"ls", "finish"}) {
		t.Errorf("offered: %v", got)
	}
	_ = work.Run(t.Context())
	state := work.Log.State()
	if state.Reads != 0 || len(state.Findings) != 0 || !strings.Contains(state.Messages[1].Content, "no such tool") || !strings.Contains(lastResult(state), "no such tool") {
		t.Errorf("%+v", state)
	}
	work.Tree = nil
	if got := names(work.tools()); !slices.Equal(got, []string{"finish"}) {
		t.Errorf("without code: %v", got)
	}
	if strings.Contains(work.prompt(), "repository") {
		t.Error("the prompt speaks of a repository")
	}
}

func TestABadTextIsRefused(t *testing.T) {
	for name, test := range map[string]struct {
		value any
		want  string
	}{
		"empty":      {" \x00 ", "is empty"},
		"wrong type": {5, "nothing was saved"},
		"too long":   {strings.Repeat("x", maxText+1), "Shorten it"},
	} {
		work := textWork(t, nil, fake.Steps(result(test.value), fake.Reply{Break: true}))
		work.Client.MaxAnswer = 1 << 20
		work.Limits.Tokens = 100_000
		_ = work.Run(t.Context())
		if state := work.Log.State(); state.Finish != nil || !strings.Contains(lastResult(state), test.want) {
			t.Errorf("%s: %q", name, lastResult(state))
		}
	}
}
