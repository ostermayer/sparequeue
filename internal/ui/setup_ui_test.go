package ui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/setup"
	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/watch"
)

type setupFakeSource struct {
	plan          setup.Plan
	startedServer bool
	startedModel  setup.Request
	cancelled     bool
}

func (f *setupFakeSource) Snapshot(context.Context) (watch.Snapshot, error) {
	return watch.Snapshot{Role: watch.Worker}, nil
}
func (f *setupFakeSource) Mark(string, string, queue.Verdict) error { return nil }
func (f *setupFakeSource) MarkText(string, queue.Verdict) error     { return nil }
func (f *setupFakeSource) StopWorker(context.Context) error         { return nil }
func (f *setupFakeSource) InspectSetup(context.Context) setup.Plan  { return f.plan }
func (f *setupFakeSource) StartServerSetup(context.Context) error {
	f.startedServer = true
	return nil
}
func (f *setupFakeSource) StartModelSetup(_ context.Context, req setup.Request) error {
	f.startedModel = req
	return nil
}
func (f *setupFakeSource) CancelSetup(context.Context) error {
	f.cancelled = true
	return nil
}

func TestWorkerSetupRenderAndActions(t *testing.T) {
	src := &setupFakeSource{plan: setup.Plan{NeedsLlama: true, LlamaBuild: setup.Build{Size: 31 << 20}}}
	st := State{
		Now: time.Now(),
		Snapshot: watch.Snapshot{
			Role:     watch.Worker,
			Machines: []watch.Machine{{Name: "linux-1", State: llm.Inactive}},
		},
		Details: WorkerDetails{
			Phase: "inactive",
			Setup: &setup.Progress{Active: true, Phase: "model", Detail: "qwen\x1b[31m-evil", Done: 5 << 20, Total: 10 << 20, Speed: 1 << 20},
		},
	}

	for _, dims := range [][2]int{{80, 24}, {40, 20}} {
		lines := Render(st, dims[0], dims[1])
		if len(lines) != dims[1] {
			t.Fatalf("%dx%d: got %d lines", dims[0], dims[1], len(lines))
		}
		joined := strings.Join(lines, "\n")
		if strings.Contains(joined, "\x1b[31m") {
			t.Fatalf("%dx%d: unsanitized escape in output", dims[0], dims[1])
		}
		for i, line := range lines {
			if w := text.Width(line); w > dims[0] {
				t.Fatalf("%dx%d line %d width %d > %d: %q", dims[0], dims[1], i, w, dims[0], line)
			}
		}
	}
	plain := strings.Join(Render(st, 80, 24), "\n")
	if !strings.Contains(plain, "! Setup:") || !strings.Contains(plain, "c cancel setup") {
		t.Fatalf("expected setup progress and cancel hint:\n%s", plain)
	}

	// Pressing c cancels active setup.
	_, refresh := st.Handle(t.Context(), KeyContinue, src)
	if !refresh || !src.cancelled {
		t.Fatalf("expected cancel setup call, refresh=%v cancelled=%v", refresh, src.cancelled)
	}

	// When not active, pressing u starts llama.cpp download.
	st.Details.Setup = nil
	_, refresh = st.Handle(t.Context(), KeySetup, src)
	if !refresh || !src.startedServer {
		t.Fatalf("expected server setup start, refresh=%v started=%v", refresh, src.startedServer)
	}

	// When only a sudo package remains, pressing u shows the terminal command and never starts sudo.
	src.plan = setup.Plan{Packages: []setup.SystemPackage{{Label: "Bubblewrap", Package: "bubblewrap", Command: []string{"sudo", "apt", "install", "bubblewrap"}, UsesSudo: true}}}
	_, _ = st.Handle(t.Context(), KeySetup, src)
	if !strings.Contains(st.Notice, "sudo apt install bubblewrap") {
		t.Fatalf("expected terminal command notice, got %q", st.Notice)
	}
}

func TestUIModelIDInputFlow(t *testing.T) {
	src := &setupFakeSource{}
	st := State{
		Now:      time.Now(),
		Snapshot: watch.Snapshot{Role: watch.Worker},
		View:     ViewModels,
	}
	if !strings.Contains(strings.Join(Render(st, 80, 24), "\n"), "Model: choose a number or type a Hugging Face ID") {
		t.Fatal("expected Hugging Face ID prompt in ViewModels")
	}

	// Press d to open model ID input even when there are no local models.
	st.Handle(t.Context(), KeyAlways, src)
	if st.View != ViewModelInput {
		t.Fatalf("expected ViewModelInput, got %v", st.View)
	}
	for _, r := range "org/qwen:Q4_K_M" {
		st.HandleModelInputChar(t.Context(), r, src)
	}
	_, refresh := st.HandleModelInputChar(t.Context(), '\n', src)
	if !refresh || src.startedModel.ID != "org/qwen:Q4_K_M" || st.View != ViewMain {
		t.Fatalf("expected model setup request, refresh=%v req=%+v view=%v notice=%q", refresh, src.startedModel, st.View, st.Notice)
	}
}
