package pool

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWrongSecretDoesNotBurnOtherInvite(t *testing.T) {
	base := shortDir(t)
	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := rawLn.Addr().String()
	store, err := Open(filepath.Join(base, "hub"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetListen(addr, false); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	token, _, _, err := store.CreateInvite("real-worker", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	inv, _ := ParseInvite(token)

	var ipN atomic.Int32
	ln := &overrideAddrListener{
		Listener: rawLn,
		nextIP: func() string {
			if n := ipN.Add(1); n <= 5 {
				return "198.51.100.9"
			}
			return "198.51.100.50"
		},
	}
	srv := &Server{Store: store, Now: func() time.Time { return now }, Socket: func(string) string { return "" }}
	var wg sync.WaitGroup
	wg.Go(func() { _ = srv.Serve(t.Context(), ln) })
	defer func() { _ = rawLn.Close(); wg.Wait() }()

	// Five wrong secrets from one attacker IP must not delete the open invite for real workers.
	for i := range 5 {
		wrong, _, _ := NewSecret()
		bad, _ := EncodeInvite(Invite{Address: inv.Address, Fingerprint: inv.Fingerprint, Secret: wrong})
		_, _ = StartJoin(t.Context(), filepath.Join(base, fmt.Sprintf("att-%d", i)), bad, "att")
	}
	res, err := StartJoin(t.Context(), filepath.Join(base, "real"), token, "real-worker")
	if err != nil || res.Pending == nil {
		t.Fatalf("real join failed after wrong secrets from attacker: res=%+v err=%v", res, err)
	}
}

func TestNoGlobalLimitAndIPv6PrefixLimit(t *testing.T) {
	base := shortDir(t)
	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := rawLn.Addr().String()
	store, err := Open(filepath.Join(base, "hub"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetListen(addr, false); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	token, _, _, err := store.CreateInvite("good-worker", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	inv, _ := ParseInvite(token)

	ips := make([]string, 0, 40)
	// 30 bad connections across 10 distinct addresses (3 each).
	for i := range 30 {
		ips = append(ips, fmt.Sprintf("203.0.113.%d", (i%10)+1))
	}
	// 5 bad connections from 5 distinct hosts inside the same IPv6 /64, then a 6th host in that /64.
	for i := range 6 {
		ips = append(ips, fmt.Sprintf("2001:db8:abcd:1::%x", i+1))
	}
	// Final real join from a clean address.
	ips = append(ips, "2001:db8:abcd:2::1")

	var idx atomic.Int32
	ln := &overrideAddrListener{
		Listener: rawLn,
		nextIP: func() string {
			i := int(idx.Add(1)) - 1
			if i >= len(ips) {
				return "198.51.100.200"
			}
			return ips[i]
		},
	}
	srv := &Server{
		Store:            store,
		Now:              func() time.Time { return now },
		Socket:           func(string) string { return "" },
		HandshakeTimeout: time.Second,
		JoinTimeout:      time.Second,
	}
	var wg sync.WaitGroup
	wg.Go(func() { _ = srv.Serve(t.Context(), ln) })
	defer func() { _ = rawLn.Close(); wg.Wait() }()

	cliKey, err := CreateKey(filepath.Join(base, "cli.pem"), "sparequeue-worker", false)
	if err != nil {
		t.Fatal(err)
	}
	sendBad := func(n int) {
		t.Helper()
		for range n {
			tc, err := tls.Dial("tcp", addr, pinnedHubConfig(inv.Fingerprint, ALPNJoin, &cliKey.Cert))
			if err != nil {
				t.Fatalf("bad conn dial failed: %v", err)
			}
			_, _ = tc.Write([]byte("not-json\n"))
			_, _ = readLineLimited(tc, maxJoinBytes)
			_ = tc.Close()
		}
	}
	sendBad(30)
	// 5 bad connections in the same IPv6 /64 must block the 6th host in that /64.
	sendBad(5)
	if _, err := StartJoin(t.Context(), filepath.Join(base, "v6blocked"), token, "v6b"); err == nil {
		t.Fatal("6th host in rate-limited IPv6 /64 was allowed")
	}

	// Real join from a different /64 must succeed after all 35 bad connections.
	res, err := StartJoin(t.Context(), filepath.Join(base, "real"), token, "good-worker")
	if err != nil || res.Pending == nil {
		t.Fatalf("real join failed after 30+ bad connections: res=%+v err=%v", res, err)
	}
}

func TestUsedInviteCountsPerIPAndNotifiesOnce(t *testing.T) {
	env := startTestHub(t, nil)
	now := *env.now.Load()
	var alerts atomic.Int32
	env.server.OnUsedInvite = func(UsedInviteAlert) { alerts.Add(1) }

	tok, _, _, err := env.store.CreateInvite("w1", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := StartJoin(t.Context(), filepath.Join(shortDir(t), "w1"), tok, "w1"); err != nil {
		t.Fatal(err)
	}
	// First replay triggers one alert and counts as failure #1 for 127.0.0.1.
	if _, err := StartJoin(t.Context(), filepath.Join(shortDir(t), "r1"), tok, "r1"); !errors.Is(err, ErrInviteUsed) {
		t.Fatalf("first replay err=%v, want ErrInviteUsed", err)
	}
	if got := alerts.Load(); got != 1 {
		t.Fatalf("alerts after first replay=%d, want 1", got)
	}
	hubPath := env.store.hubPath()
	beforeInfo, err := os.Stat(hubPath)
	if err != nil {
		t.Fatal(err)
	}
	// Second replay must not fire OnUsedInvite again and must not rewrite hub.json.
	if _, err := StartJoin(t.Context(), filepath.Join(shortDir(t), "r2"), tok, "r2"); !errors.Is(err, ErrInviteUsed) {
		t.Fatalf("second replay err=%v, want ErrInviteUsed", err)
	}
	if got := alerts.Load(); got != 1 {
		t.Fatalf("alerts after second replay=%d, want 1", got)
	}
	afterInfo, err := os.Stat(hubPath)
	if err != nil {
		t.Fatal(err)
	}
	if !afterInfo.ModTime().Equal(beforeInfo.ModTime()) {
		t.Fatalf("hub.json rewritten on repeated used-invite replay")
	}
	// Remaining replays hit the per-IP failure limit (total 5 failures -> blocked).
	for i := 3; i <= maxPerIPFailures; i++ {
		_, _ = StartJoin(t.Context(), filepath.Join(shortDir(t), fmt.Sprintf("r%d", i)), tok, "rx")
	}
	if env.server.limits.allowed("127.0.0.1", now) {
		t.Fatal("used-invite replays did not count toward per-IP failure limit")
	}
}

func TestMissingKeyRefusesSilentCreation(t *testing.T) {
	// Case: missing key next to pending.json or joined.json must not silently generate a new key.
	store, err := Open(filepath.Join(shortDir(t), "w"))
	if err != nil {
		t.Fatal(err)
	}
	key, err := generateKey("sparequeue-worker", false)
	if err != nil {
		t.Fatal(err)
	}
	_ = store.SavePendingJoin(key, PendingJoin{HubAddress: "127.0.0.1:7429", HubFingerprint: key.Fingerprint, WorkerName: "w1", Code: "123456"})
	_ = os.Remove(store.pendingKeyPath())
	if _, _, err := store.LoadPendingJoin(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("LoadPendingJoin without key: err=%v, want os.ErrNotExist", err)
	}
	if _, err := os.Stat(store.pendingKeyPath()); !os.IsNotExist(err) {
		t.Fatal("LoadPendingJoin silently created a new pending-key.pem")
	}
	_ = store.SaveJoined(Joined{HubAddress: "127.0.0.1:7429", HubFingerprint: key.Fingerprint, WorkerName: "w1"})
	if _, _, err := store.loadWorkerIdentity(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("loadWorkerIdentity without key: err=%v, want os.ErrNotExist", err)
	}
	if _, err := os.Stat(store.workerKeyPath()); !os.IsNotExist(err) {
		t.Fatal("loadWorkerIdentity silently created a new worker-key.pem")
	}
}

func TestDelayedPollDoesNotTouchReplacementPending(t *testing.T) {
	base := shortDir(t)
	hubKey, err := CreateKey(filepath.Join(base, "hub.pem"), "sparequeue-hub", true)
	if err != nil {
		t.Fatal(err)
	}
	wDir := filepath.Join(base, "w")
	wStore, err := Open(wDir)
	if err != nil {
		t.Fatal(err)
	}
	keyA, _ := generateKey("sparequeue-worker", false)
	keyB, _ := generateKey("sparequeue-worker", false)
	now := time.Now().UTC().Truncate(time.Second)

	for _, status := range []string{"approved", "refused"} {
		t.Run(status, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			connected := make(chan struct{})
			release := make(chan struct{})
			go func() {
				raw, err := ln.Accept()
				if err != nil {
					return
				}
				defer raw.Close()
				tc := tls.Server(raw, &tls.Config{
					MinVersion:   tls.VersionTLS13,
					MaxVersion:   tls.VersionTLS13,
					Certificates: []tls.Certificate{hubKey.Cert},
					NextProtos:   []string{ALPNPending},
					ClientAuth:   tls.RequireAnyClientCert,
				})
				if err := tc.Handshake(); err != nil {
					return
				}
				close(connected)
				<-release
				_ = writeJSONLine(tc, joinResponse{Status: status, Name: "worker-a"})
			}()

			_ = wStore.RemoveJoined()
			pendA := PendingJoin{HubAddress: ln.Addr().String(), HubFingerprint: hubKey.Fingerprint, WorkerName: "worker-a", Code: "111111", Created: now}
			if err := wStore.SavePendingJoin(keyA, pendA); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, _, err := PollPending(t.Context(), wDir)
				done <- err
			}()
			<-connected
			// Replace pending A with pending B while A's poll is in flight.
			pendB := PendingJoin{HubAddress: ln.Addr().String(), HubFingerprint: hubKey.Fingerprint, WorkerName: "worker-b", Code: "222222", Created: now.Add(time.Second)}
			if err := wStore.SavePendingJoin(keyB, pendB); err != nil {
				t.Fatal(err)
			}
			close(release)
			<-done

			gotB, gotKeyB, err := wStore.LoadPendingJoin()
			if err != nil || gotB.WorkerName != "worker-b" || gotB.Code != "222222" || gotKeyB.Fingerprint != keyB.Fingerprint {
				t.Fatalf("pending B damaged after delayed %s for A: pend=%+v err=%v", status, gotB, err)
			}
			if _, err := wStore.LoadJoined(); !errors.Is(err, ErrNotJoined) {
				t.Fatalf("delayed %s for A created joined.json over pending B", status)
			}
		})
	}
}
