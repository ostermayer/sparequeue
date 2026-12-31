package ui

import (
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/session"
	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/watch"
)

var sgrPattern = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func stripSGR(s string) string { return sgrPattern.ReplaceAllString(s, "") }

func demoHubState(now time.Time, color bool) State {
	return State{
		Now:   now,
		Color: color,
		Snapshot: watch.Snapshot{
			Role:    watch.Hub,
			Running: true,
			Machines: []watch.Machine{
				{Name: "worker-1", Model: "model-alpha", State: llm.Working, Jobs: []watch.Running{
					{Name: "auth-audit", Since: now.Add(-12*time.Minute - 5*time.Second), Steps: 6, Tokens: 4200, Speed: 44},
				}},
				{Name: "worker-2", Model: "model-beta", State: llm.Ready},
				{Name: "worker-3", Model: "model-beta", State: llm.Asleep},
				{Name: "worker-4", Model: "", State: llm.Gone},
			},
			Jobs: []queue.Job{
				{
					Name: "auth-audit", Kind: "review", Revision: "a1b2c3d4e5f6", Phase: queue.Waiting,
					Sessions: []queue.Session{{
						Number: 1, Model: "model-alpha",
						Findings: []queue.Finding{{
							ID: "1.1", Verdict: queue.Unchecked,
							Finding: session.Finding{
								Number: 1, Severity: session.High, Title: "Missing origin check",
								File: "internal/auth/check.go", Line: 42,
								Details: "Any local site can call the handler.", Evidence: "No header check on line 42.",
								Suggestion: "Verify the request origin.",
							},
						}},
						Checked: []session.Place{{File: "internal/auth/check.go", Notes: "read completely"}},
					}},
				},
				{
					Name: "docs-summary", Kind: "task", Phase: queue.Done,
					Sessions: []queue.Session{{
						Number: 1, Model: "model-beta", Ended: true,
						Text: "All five sections match the current flags.\n\nNo missing options found.", Verdict: queue.Good,
					}},
				},
				{Name: "lint-pass", Kind: "review", Phase: queue.Failed, Reason: "step limit reached"},
			},
			Models: []queue.Count{{Model: "model-alpha", Jobs: 3, Real: 2, Wrong: 1, Unchecked: 1}},
		},
	}
}

func assertLinesFit(t *testing.T, lines []string, width, height int, color bool) {
	t.Helper()
	if len(lines) != height {
		t.Fatalf("size %dx%d: got %d lines, want %d", width, height, len(lines), height)
	}
	for i, line := range lines {
		if !color && strings.ContainsRune(line, 0x1b) {
			t.Fatalf("NO_COLOR line %d contains ESC: %q", i, line)
		}
		plain := stripSGR(line)
		for _, r := range plain {
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
				t.Fatalf("line %d leaked unsafe rune %U: %q", i, r, plain)
			}
		}
		if w := text.Width(plain); w > width {
			t.Fatalf("size %dx%d line %d width %d > %d: %q", width, height, i, w, width, plain)
		}
	}
}

func TestRenderSizesAndViews(t *testing.T) {
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
	sizes := [][2]int{{80, 24}, {120, 36}, {40, 20}, {24, 10}, {40, 2}, {40, 1}}
	for _, color := range []bool{false, true} {
		for _, sz := range sizes {
			st := demoHubState(now, color)
			for _, view := range []View{ViewMain, ViewJob, ViewHelp} {
				st.View = view
				st.OpenedJob = "auth-audit"
				assertLinesFit(t, Render(st, sz[0], sz[1]), sz[0], sz[1], color)
			}
			st.View = ViewJob
			st.OpenedJob = "docs-summary"
			assertLinesFit(t, Render(st, sz[0], sz[1]), sz[0], sz[1], color)
		}
	}
}

func TestRenderNoColorAndAccent(t *testing.T) {
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
	plain := strings.Join(Render(demoHubState(now, false), 80, 24), "\n")
	for _, want := range []string{"SpareQueue", "Machines", "Now", "Next", "Done", "* working", "+ ready", "z asleep", "- gone", "auth-audit", "docs-summary", "answer [G]", "! failed"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("missing %q in plain render:\n%s", want, plain)
		}
	}
	colored := strings.Join(Render(demoHubState(now, true), 80, 24), "\n")
	if !strings.Contains(colored, sgrAccent) {
		t.Fatalf("expected 256-colour accent %q in coloured render", sgrAccent)
	}
}

func TestRenderWideAndCombiningCharacters(t *testing.T) {
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
	zalgo := "e" + strings.Repeat("\u0301", 12) + "🚀日本語テスト"
	st := demoHubState(now, false)
	st.Snapshot.Machines[0].Name = zalgo
	st.Snapshot.Machines[0].Model = "模型-" + zalgo
	st.Snapshot.Jobs[0].Name = "review-" + zalgo
	st.Snapshot.Jobs[0].Sessions[0].Findings[0].Title = "標題 " + zalgo + " extra text that wraps cleanly"
	st.Snapshot.Jobs[0].Sessions[0].Findings[0].Details = strings.Repeat("漢字テスト ", 12) + zalgo

	for _, sz := range [][2]int{{80, 24}, {40, 20}} {
		st.View = ViewMain
		assertLinesFit(t, Render(st, sz[0], sz[1]), sz[0], sz[1], false)
		st.View = ViewJob
		st.OpenedJob = st.Snapshot.Jobs[0].Name
		lines := Render(st, sz[0], sz[1])
		assertLinesFit(t, lines, sz[0], sz[1], false)
		joined := strings.Join(lines, "\n")
		if strings.Contains(joined, strings.Repeat("\u0301", 3)) {
			t.Fatalf("excessive combining marks were not capped")
		}
	}
}

func TestRenderHostileEscapesInEveryField(t *testing.T) {
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
	evil := "\x1b[31m\x1b]52;c;YQ==\x07\x1b[2J\r\u202ehostile\u2028text"

	hub := State{
		Now: now, Color: false, Err: evil, Notice: evil,
		Snapshot: watch.Snapshot{
			Role: watch.Hub, Running: true,
			Machines: []watch.Machine{{
				Name: evil, Model: evil, State: llm.MachineState(evil),
				Jobs: []watch.Running{{Name: evil, Since: now.Add(-time.Minute), Speed: 12}},
			}},
			Jobs: []queue.Job{
				{
					Name: evil, Kind: evil, Revision: evil, Wanted: evil, Phase: queue.Phase(evil), Reason: evil,
					Sessions: []queue.Session{{
						Number: 1, Model: evil, Problem: evil, Note: evil,
						Findings: []queue.Finding{{
							ID: evil, Verdict: queue.Real, Note: evil,
							Finding: session.Finding{
								Number: 1, Severity: session.Severity(evil), Title: evil, File: evil, Line: 9,
								Details: evil, Evidence: evil, Suggestion: evil,
							},
						}},
						Checked: []session.Place{{File: evil, Notes: evil}},
					}},
				},
				{
					Name: "text-" + evil, Kind: evil, Phase: queue.Done,
					Sessions: []queue.Session{{Number: 1, Model: evil, Text: evil, Verdict: queue.Bad, Note: evil, Problem: evil}},
				},
			},
			Models: []queue.Count{{Model: evil, Jobs: 1, Real: 1}},
		},
	}

	for _, color := range []bool{false, true} {
		hub.Color = color
		hub.View = ViewMain
		assertLinesFit(t, Render(hub, 80, 24), 80, 24, color)
		hub.View = ViewJob
		hub.OpenedJob = evil
		assertLinesFit(t, Render(hub, 80, 24), 80, 24, color)
		hub.OpenedJob = "text-" + evil
		assertLinesFit(t, Render(hub, 80, 24), 80, 24, color)
		hub.View = ViewHelp
		assertLinesFit(t, Render(hub, 80, 24), 80, 24, color)
	}

	workerState := State{
		Now: now, Color: false, Err: evil, Notice: evil,
		Snapshot: watch.Snapshot{
			Role: watch.Worker, Running: true,
			Machines: []watch.Machine{{Name: evil, Model: evil, State: llm.Ready}},
		},
	}
	assertLinesFit(t, Render(workerState, 80, 24), 80, 24, false)
	assertLinesFit(t, Render(workerState, 80, 24), 80, 24, true)
}

func TestRenderEmptyAndErrorStates(t *testing.T) {
	st := State{Err: "hub socket unavailable", Snapshot: watch.Snapshot{Role: watch.Hub, Running: false}}
	lines := Render(st, 80, 24)
	assertLinesFit(t, lines, 80, 24, false)
	joined := strings.Join(lines, "\n")
	for _, want := range []string{"hub (stopped)", "! Error: hub socket unavailable", "Machines", `No active work. Run sq review`, `Nothing queued. Run sq review`, "No finished work yet."} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in empty/error view:\n%s", want, joined)
		}
	}

	wst := State{Snapshot: watch.Snapshot{Role: watch.Worker, Running: false, Machines: []watch.Machine{{Name: "worker-1", State: llm.Gone}}}}
	wlines := Render(wst, 40, 20)
	assertLinesFit(t, wlines, 40, 20, false)
	if !strings.Contains(strings.Join(wlines, "\n"), "Worker is stopped.") {
		t.Fatalf("expected stopped worker note")
	}
}

func TestUseColorAndLocalErrors(t *testing.T) {
	env := func(m map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
	}
	if useColor(env(map[string]string{"NO_COLOR": "1", "TERM": "xterm-256color"})) {
		t.Fatal("expected NO_COLOR=1 to disable colour")
	}
	if !useColor(env(map[string]string{"NO_COLOR": "", "TERM": "xterm-256color"})) {
		t.Fatal("expected empty NO_COLOR to keep colour")
	}
	if useColor(env(map[string]string{"TERM": "dumb"})) {
		t.Fatal("expected TERM=dumb to disable colour")
	}
	local := Local{}
	if err := local.Mark("j", "1.1", queue.Real); err == nil {
		t.Fatal("expected error when Store is nil")
	}
	if err := local.MarkText("j", queue.Good); err == nil {
		t.Fatal("expected error when Store is nil")
	}
	src := &fakeSource{snap: demoHubState(time.Now(), false).Snapshot, markErr: errors.New("disk full")}
	st := demoHubState(time.Now(), false)
	st.View, st.OpenedJob = ViewJob, "auth-audit"
	st.Handle(t.Context(), KeyReal, src)
	if !strings.Contains(st.Notice, "disk full") {
		t.Fatalf("expected error notice, got %q", st.Notice)
	}
}
