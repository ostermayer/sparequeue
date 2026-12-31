package ui

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/watch"
)

type orderFakeSource struct {
	moves  []string
	pinned string
}

func (f *orderFakeSource) SetJobWorker(_ context.Context, _ string, worker string) error {
	f.pinned = worker
	return nil
}

func (f *orderFakeSource) Snapshot(context.Context) (watch.Snapshot, error) {
	return watch.Snapshot{Role: watch.Hub}, nil
}
func (f *orderFakeSource) Mark(string, string, queue.Verdict) error { return nil }
func (f *orderFakeSource) MarkText(string, queue.Verdict) error     { return nil }
func (f *orderFakeSource) StopWorker(context.Context) error         { return nil }
func (f *orderFakeSource) MoveMachine(_ context.Context, known []string, name string, delta int) ([]string, error) {
	f.moves = append(f.moves, name)
	out := slices.Clone(known)
	idx := slices.Index(out, name)
	if idx >= 0 {
		target := clamp(idx+delta, 0, len(out)-1)
		out[idx], out[target] = out[target], out[idx]
	}
	return out, nil
}

func TestMachinesViewReorder(t *testing.T) {
	src := &orderFakeSource{}
	st := State{
		Now:  time.Now(),
		View: ViewMachines,
		Snapshot: watch.Snapshot{
			Role: watch.Hub,
			Machines: []watch.Machine{
				{Name: "slow-box", Model: "m1", State: llm.Available},
				{Name: "fast-mac", Model: "m1", State: llm.Available},
			},
		},
	}

	// Move selection down to fast-mac, then press u to move it up to index 0.
	st.Handle(t.Context(), KeyDown, src)
	if st.SelectedMachine != 1 {
		t.Fatalf("SelectedMachine = %d, want 1", st.SelectedMachine)
	}
	_, refresh := st.Handle(t.Context(), KeySetup, src)
	if !refresh || st.SelectedMachine != 0 || st.Snapshot.Machines[0].Name != "fast-mac" {
		t.Fatalf("expected fast-mac moved to top: refresh=%v sel=%d machines=%+v", refresh, st.SelectedMachine, st.Snapshot.Machines)
	}
	if !strings.Contains(st.Notice, "Moved fast-mac up") {
		t.Fatalf("unexpected notice: %q", st.Notice)
	}

	// Press d to move fast-mac back down.
	_, refresh = st.Handle(t.Context(), KeyAlways, src)
	if !refresh || st.SelectedMachine != 1 || st.Snapshot.Machines[1].Name != "fast-mac" {
		t.Fatalf("expected fast-mac moved down: refresh=%v sel=%d machines=%+v", refresh, st.SelectedMachine, st.Snapshot.Machines)
	}

	for _, dims := range [][2]int{{80, 24}, {40, 20}} {
		lines := Render(st, dims[0], dims[1])
		if len(lines) != dims[1] {
			t.Fatalf("%dx%d: got %d lines", dims[0], dims[1], len(lines))
		}
		for i, line := range lines {
			if w := text.Width(line); w > dims[0] {
				t.Fatalf("%dx%d line %d width %d > %d: %q", dims[0], dims[1], i, w, dims[0], line)
			}
		}
	}

	// Waiting job view lets user cycle target machine (Any -> slow-box -> fast-mac -> Any).
	st.View = ViewJob
	st.OpenedJob = "w1"
	st.Snapshot.Jobs = []queue.Job{{Name: "w1", Kind: "task", Phase: queue.Waiting}}
	if !strings.Contains(strings.Join(Render(st, 80, 24), "\n"), "Machine: Any") {
		t.Fatal("expected Machine: Any in waiting job view")
	}
	st.Handle(t.Context(), KeyModel, src)
	if src.pinned != "slow-box" || st.Snapshot.Jobs[0].PinnedWorker != "slow-box" {
		t.Fatalf("expected pinned slow-box, got %q", src.pinned)
	}
	st.Handle(t.Context(), KeyModel, src)
	if src.pinned != "fast-mac" {
		t.Fatalf("expected pinned fast-mac, got %q", src.pinned)
	}
	st.Handle(t.Context(), KeyModel, src)
	if src.pinned != "" {
		t.Fatalf("expected pinned back to Any, got %q", src.pinned)
	}
}
