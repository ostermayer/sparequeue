package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/queue"
)

// TestGuardHostileClientRealHub verifies join-guard defenses against a real running Hub:
// a thief who redeems a stolen invite stays pending, gets zero jobs/code, never appears as a machine,
// never leaks the 6-digit code in hub APIs or notifications, triggers a used-invite alert on second attempt,
// and is refused after 3 wrong code tries.
func TestGuardHostileClientRealHub(t *testing.T) {
	h := testHub(t, "secret-job")
	h.Config.Workers = nil
	log := &syncBuffer{}
	h.Out = log

	var notifyMu sync.Mutex
	var notifications []string
	h.Notify = func(_ context.Context, msg string) {
		notifyMu.Lock()
		notifications = append(notifications, msg)
		notifyMu.Unlock()
	}

	pstore, err := pool.Open(h.Paths.State)
	if err != nil {
		t.Fatal(err)
	}
	if err := pstore.SetListen(reservePort(t), false); err != nil {
		t.Fatal(err)
	}
	run(t, h)
	waitFor(t, "hub control socket", func() bool {
		_, err := AskStatus(t.Context(), h.Paths)
		return err == nil
	})

	token, _, _, err := pstore.CreateInvite("stolen-target", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	// Hostile client redeems the stolen invite first.
	thiefDir := filepath.Join(t.TempDir(), "thief")
	res, err := pool.StartJoin(t.Context(), thiefDir, token, "evil-box")
	if err != nil || res.Pending == nil {
		t.Fatalf("thief StartJoin: %+v err=%v", res, err)
	}
	secretCode := res.Pending.Code

	// Thief is NOT on the hub machine board and cannot claim the job or connect over ALPNWorker.
	machines, err := AskStatus(t.Context(), h.Paths)
	if err != nil || slices.ContainsFunc(machines, func(m Machine) bool { return m.Name == res.Pending.WorkerName }) {
		t.Fatalf("pending thief appeared on board: %+v err=%v", machines, err)
	}
	if err := pool.OfferOverTLS(t.Context(), thiefDir, http.NotFoundHandler()); err == nil {
		t.Fatal("pending thief connected with OfferOverTLS")
	}

	// AskPending, hub log, and notifications MUST NEVER contain the 6-digit code.
	st, err := AskPending(t.Context(), h.Paths)
	if err != nil || len(st.Pending) != 1 || st.Pending[0].Name != "stolen-target" {
		t.Fatalf("AskPending=%+v err=%v", st, err)
	}
	rawJSON, _ := json.Marshal(st)
	if strings.Contains(string(rawJSON), secretCode) || strings.Contains(string(rawJSON), pool.FormatJoinCode(secretCode)) {
		t.Fatalf("AskPending leaked code: %s", rawJSON)
	}
	if strings.Contains(log.String(), secretCode) {
		t.Fatalf("hub log leaked code: %s", log.String())
	}
	notifyMu.Lock()
	joinedNotes := strings.Join(notifications, "\n")
	notifyMu.Unlock()
	if !strings.Contains(joinedNotes, "stolen-target wants to join") || strings.Contains(joinedNotes, secretCode) {
		t.Fatalf("notifications=%q", joinedNotes)
	}

	// Real user tries the stolen invite -> gets ErrInviteUsed without thief details, hub alerts.
	realDir := filepath.Join(t.TempDir(), "real")
	_, err = pool.StartJoin(t.Context(), realDir, token, "real-box")
	if err == nil || !strings.Contains(err.Error(), "already used") {
		t.Fatalf("real user err=%v", err)
	}
	st2, err := AskPending(t.Context(), h.Paths)
	if err != nil || len(st2.Alerts) != 1 || st2.Alerts[0].Name != "stolen-target" {
		t.Fatalf("missing used-invite alert: %+v err=%v", st2, err)
	}

	// 3 wrong tries refuse the thief and never leak the code.
	wrong := "000000"
	if secretCode == wrong {
		wrong = "999999"
	}
	for i := range 3 {
		_, err := AskAcceptWorker(t.Context(), h.Paths, "stolen-target", wrong)
		if err == nil || strings.Contains(err.Error(), secretCode) {
			t.Fatalf("try %d: err=%v", i+1, err)
		}
	}
	// Thief polling receives refused and cleans up local pending state.
	if pollSt, _, err := pool.PollPending(t.Context(), thiefDir); pollSt != "refused" || err == nil {
		t.Fatalf("thief PollPending=%q err=%v", pollSt, err)
	}
	// Job remained untouched in Waiting with zero sessions.
	job := get(t, h, "secret-job")
	if job.Phase != queue.Waiting || len(job.Sessions) != 0 {
		t.Fatalf("thief touched job: %+v", job)
	}
}
