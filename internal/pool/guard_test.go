package pool

import (
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestGuardPendingLifecycleAndRestart(t *testing.T) {
	env := startTestHub(t, nil)
	now := *env.now.Load()

	// Two unnamed pending workers wanting "gpu-box" get "gpu-box" and "gpu-box-2".
	tok1, _, _, err := env.store.CreateInvite("", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	tok2, _, _, err := env.store.CreateInvite("", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	w1Dir := filepath.Join(shortDir(t), "w1")
	w2Dir := filepath.Join(shortDir(t), "w2")
	res1, err := StartJoin(t.Context(), w1Dir, tok1, "gpu-box")
	if err != nil || res1.Pending == nil || res1.Pending.WorkerName != "gpu-box" {
		t.Fatalf("StartJoin 1: %+v err=%v", res1, err)
	}
	res2, err := StartJoin(t.Context(), w2Dir, tok2, "gpu-box")
	if err != nil || res2.Pending == nil || res2.Pending.WorkerName != "gpu-box-2" {
		t.Fatalf("StartJoin 2: %+v err=%v", res2, err)
	}

	// Worker wrote NO joined.json or worker-key.pem yet; only 0600 pending files exist.
	for _, forbidden := range []string{"joined.json", "worker-key.pem"} {
		if _, err := os.Stat(filepath.Join(w1Dir, "pool", forbidden)); !os.IsNotExist(err) {
			t.Fatalf("pending worker wrote %s before approval", forbidden)
		}
	}
	for _, req := range []string{"pending.json", "pending-key.pem"} {
		info, err := os.Stat(filepath.Join(w1Dir, "pool", req))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s perm=%o err=%v", req, info.Mode().Perm(), err)
		}
	}

	// hub.json never contains the plaintext 6-digit code, nor does PendingSummary.
	hubRaw, err := os.ReadFile(filepath.Join(env.stateDir, "pool", "hub.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(hubRaw), res1.Pending.Code) {
		t.Fatalf("hub.json leaked plaintext matching code")
	}

	// Pending worker cannot connect on ALPNWorker.
	if err := OfferOverTLS(t.Context(), w1Dir, nil); err == nil {
		t.Fatal("pending worker connected with OfferOverTLS")
	}

	// Wrong code gives tries left without leaking code; 3rd wrong code refuses and leaves a refused mark.
	wrong := "000000"
	if res1.Pending.Code == wrong {
		wrong = "111111"
	}
	for wantLeft := 2; wantLeft >= 1; wantLeft-- {
		_, left, err := env.store.AcceptPending("gpu-box", wrong, nil, now)
		if err == nil || left != wantLeft || strings.Contains(err.Error(), res1.Pending.Code) {
			t.Fatalf("wrong code try: left=%d err=%v", left, err)
		}
	}
	if _, _, err := env.store.AcceptPending("gpu-box", wrong, nil, now); !errors.Is(err, ErrCodeRefused) {
		t.Fatalf("3rd wrong try: want ErrCodeRefused, got %v", err)
	}
	// Refused worker gets ErrJoinRefused (not TLS error) and cleans up pending files.
	if st, _, err := PollPending(t.Context(), w1Dir); st != "refused" || !errors.Is(err, ErrJoinRefused) {
		t.Fatalf("PollPending refused: st=%q err=%v", st, err)
	}
	if _, err := os.Stat(filepath.Join(w1Dir, "pool", "pending.json")); !os.IsNotExist(err) {
		t.Fatal("refused worker kept pending.json")
	}

	// Restart hub and verify w2 survives pending over restart and approves as "gpu-box-2".
	env.stop()
	reopened, err := Open(env.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	ln2 := listenAgain(t, env.addr)
	srv2 := &Server{Store: reopened, Now: func() time.Time { return now }, Socket: func(string) string { return "" }}
	go func() { _ = srv2.Serve(t.Context(), ln2) }()
	defer ln2.Close()

	enrolled, _, err := reopened.AcceptPending("gpu-box-2", FormatJoinCode(res2.Pending.Code), nil, now)
	if err != nil || enrolled.Name != "gpu-box-2" {
		t.Fatalf("AcceptPending after restart: %+v err=%v", enrolled, err)
	}
	st, joined, err := PollPending(t.Context(), w2Dir)
	if err != nil || st != "approved" || joined.WorkerName != "gpu-box-2" {
		t.Fatalf("PollPending after restart: st=%q joined=%+v err=%v", st, joined, err)
	}
	if _, err := os.Stat(filepath.Join(w2Dir, "pool", "pending.json")); !os.IsNotExist(err) {
		t.Fatal("approved worker left pending.json")
	}
}

func TestGuardConcurrentAcceptAndRefuse(t *testing.T) {
	store, err := Open(filepath.Join(shortDir(t), "state"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetListen("127.0.0.1:7429", false); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	for i := range 20 {
		tok, _, _, err := store.CreateInvite("", nil, now)
		if err != nil {
			t.Fatal(err)
		}
		inv, _ := ParseInvite(tok)
		key, _ := generateKey("w", false)
		burned, err := store.BurnInvite(inv.Secret, "race-w", "127.0.0.1", now)
		if err != nil {
			t.Fatal(err)
		}
		p, err := store.AddPending(burned, "race-w", "127.0.0.1", key.Public, "482913", nil, now)
		if err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		var acceptOK, refuseOK atomic.Bool
		var wg sync.WaitGroup
		wg.Go(func() {
			<-start
			if _, _, err := store.AcceptPending(p.Name, "482913", nil, now); err == nil {
				acceptOK.Store(true)
			}
		})
		wg.Go(func() {
			<-start
			if ok, err := store.RefusePending(p.Name, now); err == nil && ok {
				refuseOK.Store(true)
			}
		})
		close(start)
		wg.Wait()
		if acceptOK.Load() == refuseOK.Load() {
			t.Fatalf("iter %d: acceptOK=%t refuseOK=%t (want exactly one winner)", i, acceptOK.Load(), refuseOK.Load())
		}
		hs, err := store.HubState()
		if err != nil {
			t.Fatal(err)
		}
		if len(hs.Pending) != 0 {
			t.Fatalf("iter %d: pending not empty after accept/refuse race: %+v", i, hs.Pending)
		}
		st, _, _ := store.PendingStatus(key.Fingerprint, now)
		if acceptOK.Load() && st != "approved" {
			t.Fatalf("iter %d: accepted worker status=%q", i, st)
		}
		if refuseOK.Load() && st != "refused" {
			t.Fatalf("iter %d: refused worker status=%q", i, st)
		}
		_, _ = store.RemoveWorker(p.Name)
	}
}

func TestGuardUsedInviteAndMidHandshakeDrop(t *testing.T) {
	env := startTestHub(t, nil)
	now := *env.now.Load()
	var alert atomic.Value
	env.server.OnUsedInvite = func(a UsedInviteAlert) { alert.Store(a) }

	// Case 1: Worker 1 succeeds (pending), Worker 2 tries same invite -> ErrInviteUsed + hub alert.
	tok, _, _, err := env.store.CreateInvite("", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	res1, err := StartJoin(t.Context(), filepath.Join(shortDir(t), "w1"), tok, "first-box")
	if err != nil || res1.Pending == nil {
		t.Fatalf("StartJoin 1: %+v err=%v", res1, err)
	}
	_, err2 := StartJoin(t.Context(), filepath.Join(shortDir(t), "w2"), tok, "second-box")
	if !errors.Is(err2, ErrInviteUsed) || strings.Contains(err2.Error(), "first-box") {
		t.Fatalf("second worker got err=%v, want ErrInviteUsed without first worker details", err2)
	}
	gotAlert, ok := alert.Load().(UsedInviteAlert)
	if !ok || gotAlert.Name != "first-box" || gotAlert.Address == "" {
		t.Fatalf("OnUsedInvite=%+v", alert.Load())
	}

	// Case 2: First client drops after step 1 before revealing nonceW -> invite burned, no pending entry.
	tokDrop, _, _, err := env.store.CreateInvite("", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	invDrop, _ := ParseInvite(tokDrop)
	cliKey, _ := generateKey("drop", false)
	tc, err := tls.Dial("tcp", env.addr, pinnedHubConfig(invDrop.Fingerprint, ALPNJoin, &cliKey.Cert))
	if err != nil {
		t.Fatal(err)
	}
	commit := sha256.Sum256(make([]byte, 32))
	_ = writeJSONLine(tc, joinRequest{
		Secret:    invDrop.Secret,
		Name:      "dropper",
		PublicKey: base64.StdEncoding.EncodeToString(cliKey.Public),
		Commit:    hex.EncodeToString(commit[:]),
	})
	if _, err := readLineLimited(tc, maxJoinBytes); err != nil {
		t.Fatal(err)
	}
	_ = tc.Close() // drop before nonceW
	time.Sleep(50 * time.Millisecond)

	pend, err := env.store.Pending(now)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pend {
		if p.Name == "dropper" {
			t.Fatal("mid-handshake drop left a pending entry")
		}
	}
	if _, err := StartJoin(t.Context(), filepath.Join(shortDir(t), "w3"), tokDrop, "after-drop"); !errors.Is(err, ErrInviteUsed) {
		t.Fatalf("invite reused after mid-handshake drop: %v", err)
	}
}

func TestGuardExpiryMarksAndPublicCheck(t *testing.T) {
	env := startTestHub(t, nil)
	now := *env.now.Load()
	tok, _, _, err := env.store.CreateInvite("exp-w", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	wDir := filepath.Join(shortDir(t), "w")
	if _, err := StartJoin(t.Context(), wDir, tok, ""); err != nil {
		t.Fatal(err)
	}
	// Polling many times must NOT trip per-IP join failure limits.
	for range maxPerIPFailures + 5 {
		if st, _, err := PollPending(t.Context(), wDir); err != nil || st != "pending" {
			t.Fatalf("PollPending: st=%q err=%v", st, err)
		}
	}
	if !env.server.limits.allowed("127.0.0.1", now) {
		t.Fatal("polling consumed join failure limit")
	}
	// After 1 hour pending expires into a refused mark; after 2 hours unknown key returns ErrJoinUnknown.
	after1h := now.Add(PendingLifetime + time.Minute)
	env.now.Store(&after1h)
	if st, _, err := PollPending(t.Context(), wDir); st != "refused" || !errors.Is(err, ErrJoinRefused) {
		t.Fatalf("expired pending poll: st=%q err=%v", st, err)
	}
	// Recreate pending.json with an unknown key and poll -> ErrJoinUnknown.
	unknownKey, _ := generateKey("unk", false)
	ws, _ := Open(wDir)
	_ = ws.SavePendingJoin(unknownKey, PendingJoin{HubAddress: env.addr, HubFingerprint: func() string { k, _ := env.store.HubKey(); return k.Fingerprint }(), WorkerName: "unk", Code: "123456"})
	if st, _, err := PollPending(t.Context(), wDir); st != "unknown" || !errors.Is(err, ErrJoinUnknown) {
		t.Fatalf("unknown key poll: st=%q err=%v", st, err)
	}

	// InviteNeedsPublicConfirm flags public IP and hostnames, allows private IPs.
	fp := strings.Repeat("a", 64)
	sec, _, _ := NewSecret()
	if need, _ := InviteNeedsPublicConfirm(Invite{Address: "10.0.0.5:7429", Alternates: []string{"100.64.0.1:7429", "[fd00::1]:7429"}, Fingerprint: fp, Secret: sec}); need {
		t.Fatal("private addresses flagged as public")
	}
	for _, pub := range []string{"198.51.100.10:7429", "hub.example.com:7429"} {
		if need, bad := InviteNeedsPublicConfirm(Invite{Address: pub, Fingerprint: fp, Secret: sec}); !need || len(bad) != 1 {
			t.Fatalf("expected public confirm for %s, got need=%t bad=%v", pub, need, bad)
		}
	}
}
