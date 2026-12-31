package session

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/ostermayer/sparequeue/internal/llm"
)

func call(id, name, arguments string) llm.ToolCall {
	return llm.ToolCall{ID: id, Type: "function", Function: llm.Function{Name: name, Arguments: arguments}}
}

func answer(calls ...llm.ToolCall) Event {
	return Event{Answer: &Answer{Message: llm.Message{Role: llm.Assistant, ToolCalls: calls}, Tokens: 10}}
}

func written(t testing.TB) (string, *State) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "1.jsonl")
	log, err := Create(path, "model-a")
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range []Event{
		answer(call("1", "read", `{"path":"a"}`), call("2", "read", `{"path":"a"}`)),
		{Result: &Result{CallID: "1", Text: "text"}},
		{Result: &Result{CallID: "2", Text: "text"}},
		answer(),
		{Hint: &Hint{Text: "use a tool"}},
		answer(call("3", "report_finding", `{}`)),
		{Result: &Result{CallID: "3", Text: "saved", Finding: &Finding{Number: 1, Title: "one"}}},
	} {
		if err := log.Append(event); err != nil {
			t.Fatal(err)
		}
	}
	log.Close()
	return path, log.State()
}

func TestReplayGivesTheSameState(t *testing.T) {
	path, live := written(t)
	replayed, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(live.Messages, replayed.Messages) || !reflect.DeepEqual(live.calls, replayed.calls) {
		t.Error("the messages or calls differ")
	}
	if replayed.Steps != 3 || replayed.Tokens != 30 || replayed.Reads != 1 || replayed.Repeats != 2 || replayed.Hints != 0 || len(replayed.Findings) != 1 {
		t.Errorf("%+v", replayed)
	}
}

func TestResumeDropsAHalfWrittenLine(t *testing.T) {
	for _, tail := range []string{`{"time":"2026-`, "{\"hint\n"} {
		path, live := written(t)
		file, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		_, _ = file.WriteString(tail)
		file.Close()
		log, err := Resume(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := log.Append(answer()); err != nil {
			t.Fatal(err)
		}
		log.Close()
		state, err := Read(path)
		if err != nil || state.Steps != live.Steps+1 {
			t.Errorf("%d steps, %v", state.Steps, err)
		}
	}
}

func TestReplayRefusesDamage(t *testing.T) {
	start := `{"start":{"model":"a"}}` + "\n"
	for name, text := range map[string]string{
		"damage in the middle": start + "{x\n" + `{"hint":{"text":"a"}}` + "\n",
		"no start":             `{"hint":{"text":"a"}}` + "\n",
		"two starts":           start + start,
		"unknown call":         start + `{"result":{"call_id":"7"}}` + "\n",
		"after the end":        start + `{"end":{"reason":""}}` + "\n" + `{"hint":{"text":"a"}}` + "\n",
		"empty event":          start + "{}\n" + start,
	} {
		if _, _, err := replay([]byte(text)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, _, err := replay([]byte(`{"sta`)); !errors.Is(err, ErrEmpty) {
		t.Errorf("got %v", err)
	}
}

func TestReadFromIncrementalAndMaxBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "1.jsonl")
	log, err := Create(path, "model-a")
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	if err := log.Append(answer(call("1", "read", `{"path":"a"}`))); err != nil {
		t.Fatal(err)
	}
	st1, off1, err := ReadFrom(path, 0, State{})
	if err != nil || st1.Steps != 1 || off1 <= 0 {
		t.Fatalf("step 1: %+v off=%d err=%v", st1, off1, err)
	}
	if err := log.Append(Event{Result: &Result{CallID: "1", Text: "ok"}}); err != nil {
		t.Fatal(err)
	}
	st2, off2, err := ReadFrom(path, off1, st1)
	if err != nil || st2.Steps != 1 || st2.Reads != 1 || off2 <= off1 {
		t.Fatalf("step 2: %+v off=%d err=%v", st2, off2, err)
	}
	// Enforces MaxBytes while still allowing End.
	log.MaxBytes = off2 + 10
	if err := log.Append(Event{Hint: &Hint{Text: "too long for cap"}}); !errors.Is(err, ErrLogTooLarge) {
		t.Fatalf("expected ErrLogTooLarge, got %v", err)
	}
	if err := log.Append(Event{End: &End{Reason: "size limit"}}); err != nil {
		t.Fatalf("End event should bypass size cap: %v", err)
	}
}

func FuzzReplay(f *testing.F) {
	path, _ := written(f)
	data, _ := os.ReadFile(path)
	f.Add(data)
	f.Add([]byte("{\"start\":{\"model\":\"a\"}}\n{\"answer\":{\"tokens\":-5}}\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		state, good, err := replay(data)
		if err == nil && (good > len(data) || state.Model == "" || state.Tokens < 0) {
			t.Errorf("good %d of %d, %+v", good, len(data), state)
		}
	})
}
