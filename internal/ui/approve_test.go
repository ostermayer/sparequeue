package ui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/watch"
)

type fakeApprovalCtrl struct {
	fakeController
	pending       []pool.PendingSummary
	alerts        []pool.UsedInviteAlert
	acceptedName  string
	acceptedCode  string
	refusedName   string
	pollStatus    string
	pollJoined    *pool.Joined
	pollCallCount int
}

func (f *fakeApprovalCtrl) PendingWorkers(context.Context) (hub.PendingState, error) {
	return hub.PendingState{Pending: f.pending, Alerts: f.alerts}, nil
}

func (f *fakeApprovalCtrl) AcceptWorker(_ context.Context, name, code string) (pool.EnrolledWorker, error) {
	f.acceptedName, f.acceptedCode = name, code
	return pool.EnrolledWorker{Name: name}, nil
}

func (f *fakeApprovalCtrl) RefuseWorker(_ context.Context, name string) error {
	f.refusedName = name
	return nil
}

func (f *fakeApprovalCtrl) PollJoin(context.Context) (string, *pool.Joined, error) {
	f.pollCallCount++
	return f.pollStatus, f.pollJoined, nil
}

func TestUIHubApproveAndWorkerPendingCode(t *testing.T) {
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
	ac := &fakeApprovalCtrl{
		fakeController: fakeController{fakeSource: fakeSource{snap: demoHubState(now, false).Snapshot}},
		pending:        []pool.PendingSummary{{ID: "i1", Name: "gpu-2", Address: "10.0.0.9", TriesLeft: 3, Expires: now.Add(time.Hour)}},
		alerts:         []pool.UsedInviteAlert{{InviteID: "i1", Name: "gpu-2", Address: "10.0.0.9"}},
	}
	st := demoHubState(now, false)
	st.refreshExtras(t.Context(), ac)
	mainScreen := strings.Join(Render(st, 80, 24), "\n")
	if !strings.Contains(mainScreen, "gpu-2 (10.0.0.9) wants to join") || !strings.Contains(mainScreen, "Someone used an invite: gpu-2 from 10.0.0.9") {
		t.Fatalf("missing hub alerts:\n%s", mainScreen)
	}

	// Press v to open ViewApprove; Enter alone leaves waiting.
	st.Handle(t.Context(), KeyApprove, ac)
	if st.View != ViewApprove {
		t.Fatalf("want ViewApprove, got %v", st.View)
	}
	approveScreen := strings.Join(Render(st, 80, 24), "\n")
	if !strings.Contains(approveScreen, "gpu-2 from 10.0.0.9") {
		t.Fatalf("missing pending row:\n%s", approveScreen)
	}
	st.HandleApproveChar(t.Context(), '\r', ac)
	if st.View != ViewMain || ac.acceptedName != "" {
		t.Fatalf("Enter alone did not leave waiting: view=%v accepted=%q", st.View, ac.acceptedName)
	}

	// Re-open, type 6-digit code, press Enter -> calls AcceptWorker.
	st.Handle(t.Context(), KeyApprove, ac)
	for _, r := range "482 913\r" {
		st.HandleApproveChar(t.Context(), r, ac)
	}
	if ac.acceptedName != "gpu-2" || ac.acceptedCode != "482 913" || st.View != ViewMain {
		t.Fatalf("approve failed: name=%q code=%q view=%v", ac.acceptedName, ac.acceptedCode, st.View)
	}

	// Re-open, press x with empty code -> opens Refuse confirm, y refuses.
	st.Handle(t.Context(), KeyApprove, ac)
	st.Handle(t.Context(), KeyAlwaysPause, ac)
	if !st.hasConfirm() || ac.refusedName != "" {
		t.Fatalf("expected Refuse confirm before refusing: confirm=%q refused=%q", st.ConfirmAction, ac.refusedName)
	}
	st.Handle(t.Context(), KeyYes, ac)
	if ac.refusedName != "gpu-2" {
		t.Fatalf("refuse failed: %q", ac.refusedName)
	}

	// Worker view displays matching code and hub-mismatch warning while pending, then polls approval.
	wCtrl := &fakeApprovalCtrl{
		fakeController: fakeController{
			fakeSource: fakeSource{snap: watch.Snapshot{Role: watch.Worker, Machines: []watch.Machine{{Name: "gpu-2", State: "inactive"}}}},
			details: WorkerDetails{Pool: PoolInfo{Pending: &pool.PendingJoin{
				HubAddress: "10.0.0.5:7429", WorkerName: "gpu-2", Code: "482913",
			}}},
		},
		pollStatus: "approved",
		pollJoined: &pool.Joined{HubAddress: "10.0.0.5:7429", WorkerName: "gpu-2", HubFingerprint: strings.Repeat("a", 64)},
	}
	wst := State{Now: now, Snapshot: wCtrl.snap, Details: wCtrl.details}
	wScreen := strings.Join(Render(wst, 90, 24), "\n")
	if !strings.Contains(wScreen, "Type this code on your hub: 482 913") || !strings.Contains(wScreen, "the invite came from another hub") {
		t.Fatalf("worker pending screen missing code/warning:\n%s", wScreen)
	}
	wst.refreshExtras(t.Context(), wCtrl)
	if !wst.Details.Pool.Joined || wCtrl.pollCallCount != 1 {
		t.Fatalf("worker did not promote on poll: joined=%t polls=%d", wst.Details.Pool.Joined, wCtrl.pollCallCount)
	}
}

func TestUIJoinConfirmPublicAndDefaultNo(t *testing.T) {
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
	sec, _, _ := pool.NewSecret()
	fp := strings.Repeat("b", 64)
	pubTok, err := pool.EncodeInvite(pool.Invite{
		Address:     "198.51.100.10:7429",
		Alternates:  []string{"10.0.0.5:7429"},
		Fingerprint: fp,
		Secret:      sec,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctrl := &fakeController{fakeSource: fakeSource{snap: watch.Snapshot{Role: watch.Worker}}}
	st := State{Now: now, Snapshot: ctrl.snap, View: ViewJoin, InviteInput: pubTok}

	// Enter opens confirmation with all addresses, key, trust text, and public warning; does NOT connect.
	st.Handle(t.Context(), KeyEnter, ctrl)
	if ctrl.joinedToken != "" || st.JoinDraft == nil {
		t.Fatalf("connected before confirmation: tok=%q", ctrl.joinedToken)
	}
	screen := strings.Join(Render(st, 100, 24), "\n")
	for _, want := range []string{"198.51.100.10:7429, 10.0.0.5:7429", fp, "Jobs from this hub will run on this model.", "not on your private network", "Connect to this public or named address? y yes N no"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("missing %q in confirm screen:\n%s", want, screen)
		}
	}
	// Default No: Enter cancels without connecting.
	st.Handle(t.Context(), KeyEnter, ctrl)
	if st.View != ViewMain || ctrl.joinedToken != "" || st.JoinDraft != nil {
		t.Fatalf("Enter on public warning did not cancel: view=%v tok=%q", st.View, ctrl.joinedToken)
	}

	// Second try: y confirms public warning, then Enter on Join? STILL cancels (default No).
	st.View, st.InviteInput = ViewJoin, pubTok
	st.Handle(t.Context(), KeyEnter, ctrl)
	st.Handle(t.Context(), KeyYes, ctrl)
	if !st.JoinPublicOK || ctrl.joinedToken != "" {
		t.Fatalf("should ask Join? after public confirm: ok=%t tok=%q", st.JoinPublicOK, ctrl.joinedToken)
	}
	screen2 := strings.Join(Render(st, 100, 24), "\n")
	if !strings.Contains(screen2, "Join? y yes N no") {
		t.Fatalf("missing Join? prompt:\n%s", screen2)
	}
	st.Handle(t.Context(), KeyEnter, ctrl)
	if ctrl.joinedToken != "" {
		t.Fatal("Enter on Join? connected instead of cancelling")
	}

	// Third try: y on public warning, then y on Join? connects with allowPublic=true.
	st.View, st.InviteInput = ViewJoin, pubTok
	st.Handle(t.Context(), KeyEnter, ctrl)
	st.Handle(t.Context(), KeyYes, ctrl)
	st.Handle(t.Context(), KeyYes, ctrl)
	if ctrl.joinedToken != pubTok || !ctrl.joinedPub {
		t.Fatalf("expected join with allowPublic=true: tok=%q pub=%t", ctrl.joinedToken, ctrl.joinedPub)
	}
}
