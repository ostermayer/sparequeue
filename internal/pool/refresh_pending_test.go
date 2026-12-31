package pool

import (
	"crypto/tls"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/files"
)

func TestAbortedJoinDoesNotSpoofUsedByAndRefuseClearsAlert(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetListen("127.0.0.1:7429", false); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	tok1, _, _, err := store.CreateInvite("", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	inv1, err := ParseInvite(tok1)
	if err != nil {
		t.Fatal(err)
	}
	tok2, _, _, err := store.CreateInvite("", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	inv2, err := ParseInvite(tok2)
	if err != nil {
		t.Fatal(err)
	}
	k1, err := generateKey("w1", false)
	if err != nil {
		t.Fatal(err)
	}
	// Worker 1 legitimately completes pending join as "w1".
	s1, err := store.BurnInvite(inv1.Secret, "w1", "10.0.0.1", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddPending(s1, "w1", "10.0.0.1", k1.Public, "123456", nil, now); err != nil {
		t.Fatal(err)
	}
	// Attacker burns inv2 claiming name "w1" and aborts before AddPending.
	if _, err := store.BurnInvite(inv2.Secret, "w1", "10.0.0.2", now); err != nil {
		t.Fatal(err)
	}
	// Second attempt on inv2 raises an alert; its Name must NOT be spoofed as "w1".
	if _, err := store.BurnInvite(inv2.Secret, "w1", "10.0.0.3", now); err != ErrInviteUsed {
		t.Fatalf("expected ErrInviteUsed, got %v", err)
	}
	alerts, err := store.UsedAlerts(now)
	if err != nil || len(alerts) != 1 {
		t.Fatalf("alerts=%+v err=%v", alerts, err)
	}
	if alerts[0].Name != "" {
		t.Fatalf("aborted inv2 spoofed UsedBy=%q", alerts[0].Name)
	}

	// Second attempt on inv1 alerts for "w1"; refusing "w1" must clear that alert.
	if _, err := store.BurnInvite(inv1.Secret, "w1", "10.0.0.4", now); err != ErrInviteUsed {
		t.Fatalf("expected ErrInviteUsed for inv1, got %v", err)
	}
	if ok, err := store.RefusePending("w1", now); err != nil || !ok {
		t.Fatalf("RefusePending(w1): ok=%t err=%v", ok, err)
	}
	alerts, err = store.UsedAlerts(now)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range alerts {
		if a.InviteID == s1.ID {
			t.Fatalf("RefusePending did not clear UsedAlert for %s", s1.ID)
		}
	}
}

func TestRefreshRequiresActiveUnburnedInviteAndCurrentAddress(t *testing.T) {
	hubState := t.TempDir()
	wrkState := t.TempDir()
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

	// Enroll w1 cleanly.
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
		t.Fatalf("PollPending: st=%q err=%v", st, err)
	}

	// Case A: forged token with real hub fingerprint + fake secret must fail refresh.
	hubKey, err := store.HubKey()
	if err != nil {
		t.Fatal(err)
	}
	forged, err := EncodeInvite(Invite{
		Address:     addr,
		Fingerprint: hubKey.Fingerprint,
		Secret:      "forged-secret-not-issued-by-hub-00000000000",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := StartJoin(t.Context(), wrkState, forged, "w1"); err == nil {
		t.Fatal("forged invite without valid secret succeeded in alpnRefresh")
	}

	// Case B: valid invite refreshes once and is burned (second use fails).
	enrolled, err := store.Workers()
	if err != nil || len(enrolled) != 1 {
		t.Fatalf("workers %+v, %v", enrolled, err)
	}
	refreshTok, _, _, err := store.CreateInvite("", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := StartJoin(t.Context(), wrkState, refreshTok, "w1"); err != nil {
		t.Fatalf("valid refresh invite failed: %v", err)
	}
	// sq invite waits until a worker carries the ID of its invite.
	workers, err := store.Workers()
	if err != nil || len(workers) != 1 || workers[0].InviteID == enrolled[0].InviteID {
		t.Fatalf("refresh is not visible to sq invite: %+v, %v", workers, err)
	}
	if _, err := StartJoin(t.Context(), wrkState, refreshTok, "w1"); err == nil {
		t.Fatal("reusing burned refresh invite unexpectedly succeeded")
	}

	// Case C: listener address removed from hub state -> connected() returns error and refresh fails.
	if err := store.SetAddresses([]string{"127.0.0.1:1"}, false); err != nil {
		t.Fatal(err)
	}
	refreshTok2, _, _, err := store.CreateInvite("", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	// Replace address in token with still-listening removed addr to simulate race with retiring listener.
	inv2, err := ParseInvite(refreshTok2)
	if err != nil {
		t.Fatal(err)
	}
	inv2.Address = addr
	inv2.Alternates = nil
	retiringTok, err := EncodeInvite(inv2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := StartJoin(t.Context(), wrkState, retiringTok, "w1"); err == nil {
		t.Fatal("refresh against removed hub address unexpectedly succeeded")
	}
}

func TestALPNPendingNoDiskLockBeforeAuthAndNeverCountsRateLimit(t *testing.T) {
	hubState := t.TempDir()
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
	if _, err := store.HubKey(); err != nil {
		t.Fatal(err)
	}
	srv := &Server{Store: store, Socket: func(string) string { return "" }}
	go func() { _ = srv.Serve(t.Context(), ln) }()
	// Ensure Serve has passed HubKey() and entered Accept() before taking pool.lock.
	if probe, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{
		MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13,
		NextProtos: []string{"probe"}, InsecureSkipVerify: true,
	}); err == nil {
		_ = probe.Close()
	}

	// Hold exclusive pool.lock on disk while dialing ALPNPending with an unknown cert.
	lock, err := files.Lock(filepath.Join(hubState, "pool", "pool.lock"))
	if err != nil {
		t.Fatal(err)
	}
	unkKey, err := generateKey("unknown", false)
	if err != nil {
		lock.Close()
		t.Fatal(err)
	}
	start := time.Now()
	cfg := &tls.Config{
		MinVersion:         tls.VersionTLS13,
		MaxVersion:         tls.VersionTLS13,
		NextProtos:         []string{ALPNPending},
		Certificates:       []tls.Certificate{unkKey.Cert},
		InsecureSkipVerify: true,
	}
	c, err := tls.Dial("tcp", ln.Addr().String(), cfg)
	if err == nil {
		var buf [8]byte
		_, _ = c.Read(buf[:])
		_ = c.Close()
	}
	elapsed := time.Since(start)
	lock.Close()
	if elapsed > time.Second {
		t.Fatalf("unauthenticated ALPNPending blocked on pool.lock for %v", elapsed)
	}

	// Failed ALPNPending handshakes must NOT count toward per-IP failureLimiter.
	for range maxPerIPFailures + 2 {
		c, err := tls.Dial("tcp", ln.Addr().String(), cfg)
		if err == nil {
			var buf [8]byte
			_, _ = c.Read(buf[:])
			_ = c.Close()
		}
	}
	if !srv.limits.allowed("127.0.0.1", time.Now()) {
		t.Fatal("ALPNPending handshakes tripped per-IP failureLimiter")
	}
}
