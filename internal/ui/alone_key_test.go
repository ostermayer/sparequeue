package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/setup"
	"github.com/ostermayer/sparequeue/internal/watch"
)

func TestNeedsAloneKeyGuardsWorkerMainActionsAndModelEnter(t *testing.T) {
	st := State{
		View:     ViewMain,
		Snapshot: watch.Snapshot{Role: watch.Worker, Running: true},
		Details: WorkerDetails{
			Pool:  PoolInfo{Joined: true},
			Setup: &setup.Progress{Active: true, Phase: "model"},
		},
	}
	// Keys that change state in worker main view must require being alone.
	for _, k := range []Key{KeyAvailable, KeySetup, KeyContinue, KeyStop, KeyLeave, KeyPause} {
		if !st.needsAloneKey(k) {
			t.Fatalf("worker main key %v should be guarded by needsAloneKey", k)
		}
	}
	// Moving and opening non-mutating views must stay immediate.
	for _, k := range []Key{KeyUp, KeyDown, KeyModel, KeyPower, KeyHistory} {
		if st.needsAloneKey(k) {
			t.Fatalf("worker navigation/open-view key %v should stay immediate", k)
		}
	}
	// Model picker: Enter must require being alone; navigation stays immediate.
	st.View = ViewModels
	if !st.needsAloneKey(KeyEnter) {
		t.Fatal("ViewModels KeyEnter must be guarded by needsAloneKey")
	}
	for _, k := range []Key{KeyUp, KeyDown, KeyEsc} {
		if st.needsAloneKey(k) {
			t.Fatalf("ViewModels key %v should stay immediate", k)
		}
	}

	// Verify dispatchEvent ignores pasted KeyAvailable ('a' followed by trailing text).
	st.View = ViewMain
	ctrl := &fakeController{}
	done := make(chan struct{})
	defer close(done)
	r := startInputReader(strings.NewReader("aextra"), done, 10*time.Millisecond)
	ev := <-r.events
	st.dispatchEvent(t.Context(), ev, ctrl, r, 25*time.Millisecond)
	if len(ctrl.availCalls) != 0 || st.Notice != "Extra text was ignored." {
		t.Fatalf("pasted 'a' was not ignored: availCalls=%v notice=%q", ctrl.availCalls, st.Notice)
	}
}
