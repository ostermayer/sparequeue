package pool

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/transport"
)

func TestFailedJoinsPreserveExistingMembership(t *testing.T) {
	env := startTestHub(t, nil)
	token, _, _, err := env.store.CreateInvite("worker-a", nil, *env.now.Load())
	if err != nil {
		t.Fatal(err)
	}
	workerState := filepath.Join(shortDir(t), "wstate")
	if _, err := joinAndApprove(t.Context(), env.store, nil, *env.now.Load(), workerState, token, ""); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(workerState, "pool", "worker-key.pem")
	joinedPath := filepath.Join(workerState, "pool", "joined.json")
	origKey, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	origJoined, err := os.ReadFile(joinedPath)
	if err != nil {
		t.Fatal(err)
	}

	// 1. False hub (mismatched hub fingerprint).
	fakeHub := startTestHub(t, nil)
	otherKey, err := CreateKey(filepath.Join(shortDir(t), "other.pem"), "sparequeue-hub", true)
	if err != nil {
		t.Fatal(err)
	}
	secret, _, _ := NewSecret()
	falseTok, err := EncodeInvite(Invite{Address: fakeHub.addr, Fingerprint: otherKey.Fingerprint, Secret: secret})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := StartJoin(t.Context(), workerState, falseTok, "worker-b"); err == nil {
		t.Fatal("false hub join succeeded")
	}

	// 2. Wrong secret against a hub with an active invite.
	tok2, _, _, err := fakeHub.store.CreateInvite("worker-b", nil, *fakeHub.now.Load())
	if err != nil {
		t.Fatal(err)
	}
	inv2, _ := ParseInvite(tok2)
	wrongSecret, _, _ := NewSecret()
	wrongTok, err := EncodeInvite(Invite{Address: inv2.Address, Fingerprint: inv2.Fingerprint, Secret: wrongSecret})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := StartJoin(t.Context(), workerState, wrongTok, "worker-b"); err == nil {
		t.Fatal("wrong secret join succeeded")
	}

	// 3. Expired invite.
	expired := fakeHub.now.Load().Add(InviteLifetime + time.Second)
	fakeHub.now.Store(&expired)
	if _, err := StartJoin(t.Context(), workerState, tok2, "worker-b"); err == nil {
		t.Fatal("expired invite join succeeded")
	}

	// 4. Unreachable hub.
	deadLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadAddr := deadLn.Addr().String()
	_ = deadLn.Close()
	deadTok, err := EncodeInvite(Invite{Address: deadAddr, Fingerprint: otherKey.Fingerprint, Secret: secret})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := StartJoin(t.Context(), workerState, deadTok, "worker-b"); err == nil {
		t.Fatal("unreachable hub join succeeded")
	}

	// Existing key and joined record must be byte-for-byte intact with mode 0600.
	gotKey, err := os.ReadFile(keyPath)
	if err != nil || !bytes.Equal(gotKey, origKey) {
		t.Fatalf("worker-key.pem changed after failed joins (err=%v)", err)
	}
	gotJoined, err := os.ReadFile(joinedPath)
	if err != nil || !bytes.Equal(gotJoined, origJoined) {
		t.Fatalf("joined.json changed after failed joins (err=%v)", err)
	}
	for _, p := range []string{keyPath, joinedPath} {
		info, err := os.Stat(p)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s perm=%o err=%v, want 0600", p, info.Mode().Perm(), err)
		}
	}

	// OfferOverTLS to original hub A must still succeed.
	wCtx, wCancel := context.WithCancel(context.Background())
	defer wCancel()
	go func() {
		_ = OfferOverTLS(wCtx, workerState, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, "ok")
		}))
	}()
	sock := filepath.Join(env.runDir, "workers", "worker-a.sock")
	waitSocket(t, sock)
	resp, err := transport.Client(sock).Get("http://worker/status")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "ok" {
		t.Fatalf("hub A offer failed: status=%d body=%q", resp.StatusCode, body)
	}

	// Failed join on a fresh stateDir must not write worker-key.pem or joined.json.
	freshState := filepath.Join(shortDir(t), "fresh")
	if _, err := StartJoin(t.Context(), freshState, deadTok, "worker-b"); err == nil {
		t.Fatal("fresh failed join succeeded")
	}
	for _, name := range []string{"worker-key.pem", "joined.json"} {
		if _, err := os.Stat(filepath.Join(freshState, "pool", name)); !os.IsNotExist(err) {
			t.Fatalf("failed join left %s behind (err=%v)", name, err)
		}
	}
}

func TestWildcardListenRefusesCreateInviteAndValidateEdges(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	for _, wild := range []string{":7429", "0.0.0.0:7429", "[::]:7429"} {
		norm, isPub, err := ValidateListen(wild, true, false)
		if err != nil || !isPub {
			t.Fatalf("ValidateListen(%q, public) = %q, %t, %v", wild, norm, isPub, err)
		}
		store, err := Open(filepath.Join(shortDir(t), "state"))
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SetListen(norm, true); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := store.CreateInvite("worker-1", nil, now); err == nil {
			t.Fatalf("CreateInvite succeeded for wildcard listen %q", wild)
		} else if !strings.Contains(err.Error(), "sq hub listen ADDRESS:PORT") {
			t.Fatalf("wildcard error %q missing sq hub listen hint", err)
		}
		st, err := store.HubState()
		if err != nil || len(st.Invites) != 0 {
			t.Fatalf("wildcard failure saved invites: %+v err=%v", st.Invites, err)
		}
	}

	// Zoned IPv6 must be rejected by ValidateListen even with --public.
	for _, zoned := range []string{"[fe80::1%eth0]:7429", "[::1%lo]:7429"} {
		if _, _, err := ValidateListen(zoned, true, false); err == nil {
			t.Fatalf("ValidateListen accepted zoned IPv6 %q", zoned)
		}
	}

	// Undialable addresses must be rejected by EncodeInvite / ParseInvite.
	fp := strings.Repeat("a", 64)
	sec, _, _ := NewSecret()
	badAddrs := []string{
		":7429",
		"0.0.0.0:7429",
		"[::]:7429",
		"[::ffff:0.0.0.0]:7429",
		"224.0.0.1:7429",
		"[ff02::1]:7429",
		"[fe80::1%eth0]:7429",
	}
	for _, addr := range badAddrs {
		inv := Invite{Address: addr, Fingerprint: fp, Secret: sec}
		if _, err := EncodeInvite(inv); err == nil {
			t.Fatalf("EncodeInvite accepted undialable address %q", addr)
		}
		raw, _ := json.Marshal(inv)
		tok := InvitePrefix + base64.RawURLEncoding.EncodeToString(raw)
		if _, err := ParseInvite(tok); err == nil {
			t.Fatalf("ParseInvite accepted undialable address %q", addr)
		}
	}
}

func TestJoinReturnsFixedErrorAndRejectsControlChars(t *testing.T) {
	base := shortDir(t)
	hubKey, err := CreateKey(filepath.Join(base, "hub.pem"), "sparequeue-hub", true)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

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
			NextProtos:   []string{ALPNJoin},
		})
		if err := tc.Handshake(); err != nil {
			return
		}
		_, _ = readLineLimited(tc, maxJoinBytes)
		_ = writeJSONLine(tc, joinNonceMsg{Error: "spoofed\r\n\x1b[31merror"})
	}()

	sec, _, _ := NewSecret()
	tok, err := EncodeInvite(Invite{Address: ln.Addr().String(), Fingerprint: hubKey.Fingerprint, Secret: sec})
	if err != nil {
		t.Fatal(err)
	}
	_, err = StartJoin(t.Context(), filepath.Join(base, "w"), tok, "worker-1")
	if !errors.Is(err, ErrInviteRefused) || err != ErrInviteRefused {
		t.Fatalf("got err=%v, want exact ErrInviteRefused", err)
	}

	// Control, whitespace, and Unicode format characters in Address must be rejected.
	fp := strings.Repeat("b", 64)
	badCtrl := []string{
		"192.0.2.1\r:7429",
		"192.0.2.1\n:7429",
		"192.0.2.1\t:7429",
		"192.0.2.1 :7429",
		"192.0.2.1\x1b[31m:7429",
		"192.0.2.1\x00:7429",
		"192.0.2.1\u202e:7429",
		"192.0.2.1\u0085:7429",
	}
	for _, addr := range badCtrl {
		inv := Invite{Address: addr, Fingerprint: fp, Secret: sec}
		if _, err := EncodeInvite(inv); err == nil {
			t.Fatalf("EncodeInvite accepted control/format char address %q", addr)
		}
		raw, _ := json.Marshal(inv)
		tok := InvitePrefix + base64.RawURLEncoding.EncodeToString(raw)
		if _, err := ParseInvite(tok); err == nil {
			t.Fatalf("ParseInvite accepted control/format char address %q", addr)
		}
	}
}
