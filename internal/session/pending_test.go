package session

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ostermayer/sparequeue/internal/llm"
)

func TestCreatePendingLeavesNoFileUntilFirstEvent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "1.jsonl")
	log, err := CreatePending(path, "model-a", "worker-1")
	if err != nil {
		t.Fatal(err)
	}
	if log.State().Model != "model-a" || log.State().Worker != "worker-1" {
		t.Fatalf("state=%+v", log.State())
	}
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected no file on disk when no event was appended, got err=%v", err)
	}

	log2, err := CreatePending(path, "model-a", "worker-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := log2.Append(Event{Answer: &Answer{Message: llm.Message{Role: llm.Assistant, Content: "ok"}, Tokens: 5}}); err != nil {
		t.Fatal(err)
	}
	if err := log2.Close(); err != nil {
		t.Fatal(err)
	}
	state, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if state.Model != "model-a" || state.Worker != "worker-1" || state.Steps != 1 {
		t.Fatalf("unexpected replayed state: %+v", state)
	}
}
