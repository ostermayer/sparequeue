package ui

import (
	"bytes"
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/watch"
)

type fakeController struct {
	fakeSource
	details     WorkerDetails
	joinedToken string
	joinedPub   bool
	leftCount   int
	selectedMod string
	availCalls  []bool
	pauseCalls  []bool
	powerSaved  []PowerSettings
	answers     []string
}

func (f *fakeController) WorkerDetails(context.Context) WorkerDetails {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.details
}

func (f *fakeController) JoinPool(_ context.Context, invite string, allowPublic bool) (pool.JoinResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.joinedToken = invite
	f.joinedPub = allowPublic
	j := pool.Joined{HubAddress: "10.0.0.5:7429", HubFingerprint: strings.Repeat("a", 64), WorkerName: "worker-2"}
	f.details.Pool = PoolInfo{Joined: true, HubAddress: j.HubAddress, HubFingerprint: j.HubFingerprint, WorkerName: j.WorkerName}
	return pool.JoinResult{Joined: &j}, nil
}

func (f *fakeController) LeavePool(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.leftCount++
	f.details.Pool = PoolInfo{}
	f.snap.Running = false
	return nil
}

func (f *fakeController) CreateInvite(context.Context) (string, string, time.Time, error) {
	return "sq1.exampletoken", "10.0.0.5:7429", time.Date(2026, 12, 29, 18, 10, 0, 0, time.UTC), nil
}

func (f *fakeController) SelectModel(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.selectedMod = name
	return nil
}

func (f *fakeController) SetAvailable(_ context.Context, available bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.availCalls = append(f.availCalls, available)
	f.snap.Running = available
	return nil
}

func (f *fakeController) PauseWorker(_ context.Context, paused bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pauseCalls = append(f.pauseCalls, paused)
	f.details.Paused = paused
	return nil
}

func (f *fakeController) SetPower(_ context.Context, settings PowerSettings) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.powerSaved = append(f.powerSaved, settings)
	f.details.Power.Settings = settings
	return nil
}

func (f *fakeController) AnswerQuestion(_ context.Context, id, choice string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers = append(f.answers, id+":"+choice)
	f.details.Power.Question = nil
	return nil
}

func TestWorkerNewStatesPowerAndJoinViews(t *testing.T) {
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		state  llm.MachineState
		detail string
		want   string
	}{
		{"inactive", "", "- inactive"},
		{"available", "", "+ available"},
		{"loading", "", "~ loading"},
		{"working", "", "* working"},
		{"paused", "on battery", "= paused: on battery"},
		{"problem", "install bwrap", "! problem: install bwrap"},
	} {
		st := State{
			Now: now,
			Snapshot: watch.Snapshot{
				Role: watch.Worker, Running: true,
				Machines: []watch.Machine{{Name: "worker-1", Model: "local-8b", State: tc.state}},
			},
			Details: WorkerDetails{
				StateDetail: tc.detail,
				Power: PowerState{
					HasBattery: true, OnBattery: true, Percent: 81,
					Settings: DefaultPowerSettings(),
					Question: &PowerQuestion{Prompt: "On battery (81%). Work anyway?", Deadline: now.Add(45 * time.Second)},
				},
				Models: []ModelChoice{
					{Name: "small-4b", SizeBytes: 3 << 30, Fits: true, Selected: true},
					{Name: "huge-70b", SizeBytes: 42 << 30, Fits: false},
				},
				Missing: []string{"install llama-server"},
			},
		}
		for _, view := range []View{ViewMain, ViewJoin, ViewModels, ViewPower, ViewHelp} {
			st.View = view
			for _, sz := range [][2]int{{80, 24}, {40, 20}, {24, 10}} {
				assertLinesFit(t, Render(st, sz[0], sz[1]), sz[0], sz[1], false)
				assertLinesFit(t, Render(st, sz[0], sz[1]), sz[0], sz[1], true)
			}
		}
		st.View = ViewMain
		plain := strings.Join(Render(st, 80, 24), "\n")
		if !strings.Contains(plain, tc.want) {
			t.Fatalf("state %q: missing %q in:\n%s", tc.state, tc.want, plain)
		}
		if !strings.Contains(plain, "On battery (81%). Work anyway?") {
			t.Fatalf("missing open power question banner")
		}
	}
}

func TestWorkerInteractionsJoinModelPowerAndQuestion(t *testing.T) {
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
	ctrl := &fakeController{
		fakeSource: fakeSource{snap: watch.Snapshot{
			Role: watch.Worker, Running: false,
			Machines: []watch.Machine{{Name: "worker-1", State: "inactive"}},
		}},
		details: WorkerDetails{
			Power: PowerState{
				HasBattery: true, OnBattery: true, Percent: 75,
				Settings: DefaultPowerSettings(),
				Question: &PowerQuestion{ID: "q1", Prompt: "On battery (75%). Work anyway?", Deadline: now.Add(30 * time.Second)},
			},
			Models: []ModelChoice{
				{Name: "alpha-8b", SizeBytes: 5 << 30, Fits: true},
				{Name: "beta-14b", SizeBytes: 9 << 30, Fits: true},
			},
		},
	}
	st := State{Now: now, Snapshot: ctrl.snap, Details: ctrl.details}

	// Answer open power question with c (continue).
	st.Handle(t.Context(), KeyContinue, ctrl)
	if len(ctrl.answers) != 1 || ctrl.answers[0] != "q1:continue" {
		t.Fatalf("answers=%v", ctrl.answers)
	}

	// Open Join view and paste a real invite token (may contain command letters), then confirm with y.
	st.Handle(t.Context(), KeyInvite, ctrl)
	if st.View != ViewJoin {
		t.Fatalf("expected ViewJoin, got %v", st.View)
	}
	sec, _, _ := pool.NewSecret()
	token, err := pool.EncodeInvite(pool.Invite{Address: "10.0.0.5:7429", Fingerprint: strings.Repeat("a", 64), Secret: sec})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range token + "Z" {
		st.HandleInviteChar(t.Context(), r, ctrl)
	}
	st.HandleInviteChar(t.Context(), 0x7f, ctrl) // backspace removes Z
	st.HandleInviteChar(t.Context(), '\r', ctrl)
	if st.View != ViewJoin || st.JoinDraft == nil || ctrl.joinedToken != "" {
		t.Fatalf("Enter must open confirm screen, not join at once: view=%v draft=%v tok=%q", st.View, st.JoinDraft, ctrl.joinedToken)
	}
	st.Handle(t.Context(), KeyYes, ctrl)
	if st.View != ViewMain || ctrl.joinedToken != token || !st.Details.Pool.Joined || ctrl.joinedPub {
		t.Fatalf("join failed: view=%v token=%q joined=%t pub=%t", st.View, ctrl.joinedToken, st.Details.Pool.Joined, ctrl.joinedPub)
	}

	// Select second model.
	st.Handle(t.Context(), KeyModel, ctrl)
	st.Handle(t.Context(), KeyDown, ctrl)
	st.Handle(t.Context(), KeyEnter, ctrl)
	if ctrl.selectedMod != "beta-14b" || st.View != ViewMain {
		t.Fatalf("selected=%q view=%v", ctrl.selectedMod, st.View)
	}

	// Edit power settings: change on_battery and min_battery.
	st.Handle(t.Context(), KeyPower, ctrl)
	st.Handle(t.Context(), KeyEnter, ctrl) // ask -> pause
	st.Handle(t.Context(), KeyDown, ctrl)
	st.Handle(t.Context(), KeyDown, ctrl)
	st.Handle(t.Context(), KeyDown, ctrl)  // min_battery row
	st.Handle(t.Context(), KeyRight, ctrl) // 40 -> 45
	st.Handle(t.Context(), KeyEsc, ctrl)
	if got := st.Details.Power.Settings; got.OnBattery != "pause" || got.MinBattery != 45 {
		t.Fatalf("unexpected power settings: %+v", got)
	}

	// Switch to Available, then Pause, then Resume.
	st.Handle(t.Context(), KeyAvailable, ctrl)
	st.Handle(t.Context(), KeyPause, ctrl)
	st.Handle(t.Context(), KeyPause, ctrl)
	if len(ctrl.availCalls) != 1 || !ctrl.availCalls[0] || len(ctrl.pauseCalls) != 2 || !ctrl.pauseCalls[0] || ctrl.pauseCalls[1] {
		t.Fatalf("avail=%v pause=%v", ctrl.availCalls, ctrl.pauseCalls)
	}
}

func TestRunPasteInviteEndToEnd(t *testing.T) {
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
	ctrl := &fakeController{
		fakeSource: fakeSource{snap: watch.Snapshot{
			Role: watch.Worker, Running: false,
			Machines: []watch.Machine{{Name: "worker-1", State: "inactive"}},
		}},
		details: WorkerDetails{Power: PowerState{Settings: DefaultPowerSettings()}},
	}
	pr, pw := io.Pipe()
	defer pw.Close()
	var out bytes.Buffer
	var mu sync.Mutex
	done := make(chan error, 1)
	sec, _, _ := pool.NewSecret()
	token, err := pool.EncodeInvite(pool.Invite{Address: "10.0.0.5:7429", Fingerprint: strings.Repeat("a", 64), Secret: sec})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		done <- run(t.Context(), ctrl, terminal{
			in: pr, out: &syncWriter{mu: &mu, w: &out},
			enter: func() (func(), error) { return func() {}, nil },
			size:  func() (int, int) { return 80, 24 },
			now:   func() time.Time { return now },
			tick:  time.Hour,
			quiet: 20 * time.Millisecond,
		})
	}()
	// Wait for each rendered view before sending the next key.
	waitOutContains(t, &out, &mu, "SpareQueue", 5*time.Second)
	_, _ = pw.Write([]byte("i"))
	waitOutContains(t, &out, &mu, "Join Pool", 5*time.Second)
	_, _ = pw.Write([]byte(token + "\r"))
	waitOutContains(t, &out, &mu, "Confirm Join", 5*time.Second)
	_, _ = pw.Write([]byte("y"))
	waitOutContains(t, &out, &mu, "Jobs from this hub run on your local model.", 5*time.Second)
	_, _ = pw.Write([]byte("q"))
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("UI did not exit after q")
	}
	if ctrl.joinedToken != token {
		t.Fatalf("joinedToken=%q, want %q", ctrl.joinedToken, token)
	}
}

func TestHubCreateInviteView(t *testing.T) {
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
	ctrl := &fakeController{fakeSource: fakeSource{snap: demoHubState(now, false).Snapshot}}
	st := demoHubState(now, false)
	st.Handle(t.Context(), KeyInvite, ctrl)
	if st.View != ViewInvite || st.CreatedInvite != "sq1.exampletoken" {
		t.Fatalf("view=%v invite=%q", st.View, st.CreatedInvite)
	}
	rendered := strings.Join(Render(st, 80, 24), "\n")
	if !strings.Contains(rendered, "will see the code of the jobs") {
		t.Fatalf("missing hub trust disclosure:\n%s", rendered)
	}
	st.Handle(t.Context(), KeyEsc, ctrl)
	if st.View != ViewMain {
		t.Fatalf("expected return to ViewMain")
	}
}
