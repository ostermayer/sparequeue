package pool

import (
	"crypto/tls"
	"net"
	"testing"
	"time"
)

func TestWildcardListenMatchesLocalAddressPortAndFamily(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	if err := store.SetListen("127.0.0.1:"+port, false); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	srv := &Server{Store: store, Socket: func(string) string { return "" }}
	go func() { _ = srv.Serve(t.Context(), ln) }()

	// Create enroll + refresh invites, then switch hub to --public wildcard 0.0.0.0:<port>.
	tok, _, _, err := store.CreateInvite("w1", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	rtok, _, _, err := store.CreateInvite("", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetListen("0.0.0.0:"+port, true); err != nil {
		t.Fatal(err)
	}
	wrkState := t.TempDir()
	res, err := StartJoin(t.Context(), wrkState, tok, "w1")
	if err != nil || res.Pending == nil {
		t.Fatalf("StartJoin: %+v err=%v", res, err)
	}
	w, _, err := store.AcceptPending("w1", res.Pending.Code, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if st, _, err := PollPending(t.Context(), wrkState); err != nil || st != "approved" {
		t.Fatalf("PollPending: %q err=%v", st, err)
	}

	// connected() must accept 127.0.0.1:<port> for 0.0.0.0:<port>, reject wrong port or IPv6.
	if err := store.connected(w.Fingerprint, "127.0.0.1:"+port); err != nil {
		t.Fatalf("connected() rejected wildcard IPv4 local addr: %v", err)
	}
	if err := store.connected(w.Fingerprint, "127.0.0.1:1"); err == nil {
		t.Fatal("connected() accepted wrong port")
	}
	if err := store.connected(w.Fingerprint, "[::1]:"+port); err == nil {
		t.Fatal("connected() accepted IPv6 against 0.0.0.0 wildcard")
	}

	// burnRefreshConnected via StartJoin refresh must succeed on 0.0.0.0:<port>.
	if _, err := StartJoin(t.Context(), wrkState, rtok, "w1"); err != nil {
		t.Fatalf("refresh against wildcard hub failed: %v", err)
	}
}

func TestRefreshFailureCountsInLimiterAndBlockedAddressRefused(t *testing.T) {
	hubState, wrkState := t.TempDir(), t.TempDir()
	store, err := Open(hubState)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	addr := ln.Addr().String()
	if err := store.SetListen(addr, false); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	srv := &Server{Store: store, Socket: func(string) string { return "" }}
	go func() { _ = srv.Serve(t.Context(), ln) }()

	tok, _, _, err := store.CreateInvite("w1", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	res, err := StartJoin(t.Context(), wrkState, tok, "w1")
	if err != nil || res.Pending == nil {
		t.Fatalf("StartJoin: %+v err=%v", res, err)
	}
	if _, _, err := store.AcceptPending("w1", res.Pending.Code, nil, now); err != nil {
		t.Fatal(err)
	}
	if st, _, err := PollPending(t.Context(), wrkState); err != nil || st != "approved" {
		t.Fatalf("PollPending: %q err=%v", st, err)
	}

	hubKey, _ := store.HubKey()
	badTok, _ := EncodeInvite(Invite{
		Address:     addr,
		Fingerprint: hubKey.Fingerprint,
		Secret:      "wrong-refresh-secret-0000000000000000000000",
	})
	for range maxPerIPFailures {
		_, _ = StartJoin(t.Context(), wrkState, badTok, "w1")
	}
	if srv.limits.allowed("127.0.0.1", time.Now()) {
		t.Fatal("failed alpnRefresh attempts did not trip failure limiter")
	}
	// A valid refresh from the blocked IP must now be refused.
	goodTok, _, _, err := store.CreateInvite("", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := StartJoin(t.Context(), wrkState, goodTok, "w1"); err == nil {
		t.Fatal("blocked IP was still allowed to refresh")
	}
}

func TestPendingPollsNeitherCountNorBlockInFailureLimiter(t *testing.T) {
	hubState, wrkState, newWrkState := t.TempDir(), t.TempDir(), t.TempDir()
	store, err := Open(hubState)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := store.SetListen(ln.Addr().String(), false); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	srv := &Server{Store: store, Socket: func(string) string { return "" }}
	go func() { _ = srv.Serve(t.Context(), ln) }()

	tok1, _, _, err := store.CreateInvite("w1", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	res1, err := StartJoin(t.Context(), wrkState, tok1, "w1")
	if err != nil || res1.Pending == nil {
		t.Fatalf("StartJoin w1: %+v err=%v", res1, err)
	}

	// Repeated unknown ALPNPending polls must NOT trip failureLimiter or block a new sq join from the same IP.
	unkKey, err := generateKey("unknown", false)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &tls.Config{
		MinVersion:         tls.VersionTLS13,
		MaxVersion:         tls.VersionTLS13,
		NextProtos:         []string{ALPNPending},
		Certificates:       []tls.Certificate{unkKey.Cert},
		InsecureSkipVerify: true,
	}
	for range maxPerIPFailures + 3 {
		c, err := tls.Dial("tcp", ln.Addr().String(), cfg)
		if err == nil {
			var b [8]byte
			_, _ = c.Read(b[:])
			_ = c.Close()
		}
	}
	if !srv.limits.allowed("127.0.0.1", time.Now()) {
		t.Fatal("unknown ALPNPending polls tripped failureLimiter")
	}
	tok2, _, _, err := store.CreateInvite("w2", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if res2, err := StartJoin(t.Context(), newWrkState, tok2, "w2"); err != nil || res2.Pending == nil {
		t.Fatalf("new sq join blocked after unknown ALPNPending polls: %+v err=%v", res2, err)
	}

	// Even when ALPNJoin failures trip failureLimiter, ALPNPending polls for a known pending worker still succeed.
	for range maxPerIPFailures {
		srv.limits.recordFailure("127.0.0.1", time.Now())
	}
	if srv.limits.allowed("127.0.0.1", time.Now()) {
		t.Fatal("expected limiter to be tripped")
	}
	st, _, err := PollPending(t.Context(), wrkState)
	if err != nil || st != "pending" {
		t.Fatalf("known pending worker blocked by IP limiter: st=%q err=%v", st, err)
	}
}

func TestThreeWrongCodesClearsUsedAlert(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetListen("127.0.0.1:7429", false); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	tok, _, _, err := store.CreateInvite("w1", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	inv, err := ParseInvite(tok)
	if err != nil {
		t.Fatal(err)
	}
	k, err := generateKey("w1", false)
	if err != nil {
		t.Fatal(err)
	}
	sInv, err := store.BurnInvite(inv.Secret, "w1", "10.0.0.1", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddPending(sInv, "w1", "10.0.0.1", k.Public, "111222", nil, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.BurnInvite(inv.Secret, "w1", "10.0.0.2", now); err != ErrInviteUsed {
		t.Fatalf("expected ErrInviteUsed, got %v", err)
	}
	for i := range MaxCodeTries {
		_, _, err = store.AcceptPending("w1", "999999", nil, now)
		if i == MaxCodeTries-1 && err != ErrCodeRefused {
			t.Fatalf("3rd wrong code err=%v, want ErrCodeRefused", err)
		}
	}
	alerts, err := store.UsedAlerts(now)
	if err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 0 {
		t.Fatalf("UsedAlert not cleared after 3 wrong codes: %+v", alerts)
	}
}

func TestAddPendingClearsUsedAlertForNextNamedReplay(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetListen("127.0.0.1:7429", false); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	tok, _, _, err := store.CreateInvite("", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	inv, err := ParseInvite(tok)
	if err != nil {
		t.Fatal(err)
	}
	sInv, err := store.BurnInvite(inv.Secret, "w1", "10.0.0.1", now)
	if err != nil {
		t.Fatal(err)
	}
	// Replay BEFORE AddPending sets UsedAlert=true with UsedBy="".
	_, first1, err := store.burnInvite(inv.Secret, "w2", "10.0.0.2", now)
	if err != ErrInviteUsed || !first1 {
		t.Fatalf("replay before AddPending: first=%t err=%v", first1, err)
	}
	k, err := generateKey("w1", false)
	if err != nil {
		t.Fatal(err)
	}
	// AddPending must clear UsedAlert so the next replay reports again with the worker's name.
	if _, err := store.AddPending(sInv, "w1", "10.0.0.1", k.Public, "111222", nil, now); err != nil {
		t.Fatal(err)
	}
	gotInv, first2, err := store.burnInvite(inv.Secret, "w2", "10.0.0.3", now)
	if err != ErrInviteUsed || !first2 || gotInv.UsedBy != "w1" {
		t.Fatalf("replay after AddPending: first=%t usedBy=%q err=%v", first2, gotInv.UsedBy, err)
	}
}
