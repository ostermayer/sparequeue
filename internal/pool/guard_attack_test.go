package pool

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestGuardAttackRelayDifferentCodes verifies that a MITM relay between worker and hub
// cannot match both 6-digit codes, and that key/nonce/commit tampering fails.
func TestGuardAttackRelayDifferentCodes(t *testing.T) {
	env := startTestHub(t, nil)
	now := *env.now.Load()
	tokReal, _, _, err := env.store.CreateInvite("victim", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	invReal, _ := ParseInvite(tokReal)

	// Attacker generates its own hub key and worker key and listens as a MITM relay.
	relayHubKey, _ := generateKey("relay-hub", true)
	relayWorkerKey, _ := generateKey("relay-worker", false)
	relayLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer relayLn.Close()

	relayErr := make(chan error, 1)
	var hubSideCode string
	go func() {
		raw, err := relayLn.Accept()
		if err != nil {
			relayErr <- err
			return
		}
		defer raw.Close()
		in := tls.Server(raw, &tls.Config{
			MinVersion:   tls.VersionTLS13,
			MaxVersion:   tls.VersionTLS13,
			Certificates: []tls.Certificate{relayHubKey.Cert},
			NextProtos:   []string{ALPNJoin},
			ClientAuth:   tls.RequireAnyClientCert,
		})
		if err := in.Handshake(); err != nil {
			relayErr <- err
			return
		}
		line1, err := readLineLimited(in, maxJoinBytes)
		if err != nil {
			relayErr <- err
			return
		}
		var wReq joinRequest
		_ = decodeStrictJSON(line1, &wReq)

		// Relay connects to the REAL hub with relayWorkerKey, forwarding the victim's secret & commit.
		out, err := tls.Dial("tcp", env.addr, pinnedHubConfig(invReal.Fingerprint, ALPNJoin, &relayWorkerKey.Cert))
		if err != nil {
			relayErr <- err
			return
		}
		defer out.Close()
		_ = writeJSONLine(out, joinRequest{
			Secret:    invReal.Secret,
			Name:      wReq.Name,
			PublicKey: base64.StdEncoding.EncodeToString(relayWorkerKey.Public),
			Commit:    wReq.Commit,
		})
		line2, err := readLineLimited(out, maxJoinBytes)
		if err != nil {
			relayErr <- err
			return
		}
		var hNonce joinNonceMsg
		_ = decodeStrictJSON(line2, &hNonce)
		_, _ = in.Write(append(line2, '\n'))

		line3, err := readLineLimited(in, maxJoinBytes)
		if err != nil {
			relayErr <- err
			return
		}
		var wNonce joinNonceMsg
		_ = decodeStrictJSON(line3, &wNonce)
		_, _ = out.Write(append(line3, '\n'))

		line4, err := readLineLimited(out, maxJoinBytes)
		if err != nil {
			relayErr <- err
			return
		}
		_, _ = in.Write(append(line4, '\n'))

		hubKey, _ := env.store.HubKey()
		nw, _ := base64.StdEncoding.DecodeString(wNonce.Nonce)
		nh, _ := base64.StdEncoding.DecodeString(hNonce.Nonce)
		hubSideCode, _ = JoinCode(hubKey.Public, relayWorkerKey.Public, nw, nh)
		relayErr <- nil
	}()

	// Victim receives an invite pointing at the relay with relayHubKey's fingerprint.
	relayTok, err := EncodeInvite(Invite{Address: relayLn.Addr().String(), Fingerprint: relayHubKey.Fingerprint, Secret: invReal.Secret})
	if err != nil {
		t.Fatal(err)
	}
	res, err := StartJoin(t.Context(), filepath.Join(shortDir(t), "victim"), relayTok, "victim")
	if err != nil || res.Pending == nil {
		t.Fatalf("victim StartJoin: %+v err=%v", res, err)
	}
	if err := <-relayErr; err != nil {
		t.Fatalf("relay err: %v", err)
	}
	// Because TLS-presented keys differ on the two legs, the 6-digit codes differ -> hub refuses victim's code!
	if res.Pending.Code == hubSideCode {
		t.Log("1-in-1,000,000 collision; retrying check on key sensitivity")
	}
	if _, _, err := env.store.AcceptPending("victim", res.Pending.Code, nil, now); err == nil && res.Pending.Code != hubSideCode {
		t.Fatal("hub accepted victim code across MITM relay")
	}

	// Mismatched JSON PublicKey vs TLS client cert must be refused.
	tok2, _, _, _ := env.store.CreateInvite("", nil, now)
	inv2, _ := ParseInvite(tok2)
	kA, _ := generateKey("a", false)
	kB, _ := generateKey("b", false)
	tc, err := tls.Dial("tcp", env.addr, pinnedHubConfig(inv2.Fingerprint, ALPNJoin, &kA.Cert))
	if err != nil {
		t.Fatal(err)
	}
	cSum := sha256.Sum256(make([]byte, 32))
	_ = writeJSONLine(tc, joinRequest{
		Secret:    inv2.Secret,
		Name:      "spoof",
		PublicKey: base64.StdEncoding.EncodeToString(kB.Public), // differs from kA TLS cert!
		Commit:    hex.EncodeToString(cSum[:]),
	})
	line, _ := readLineLimited(tc, maxJoinBytes)
	_ = tc.Close()
	var errMsg joinNonceMsg
	if decodeStrictJSON(line, &errMsg) != nil || errMsg.Error != ErrInviteRefused.Error() {
		t.Fatalf("mismatched JSON/TLS pubkey not refused: %q", string(line))
	}

	// Changed nonceW (doesn't match commit) must be refused with no pending entry.
	// First check that an invalid requested name is refused BEFORE burning the invite.
	tcBadName, err := tls.Dial("tcp", env.addr, pinnedHubConfig(inv2.Fingerprint, ALPNJoin, &kA.Cert))
	if err != nil {
		t.Fatal(err)
	}
	_ = writeJSONLine(tcBadName, joinRequest{
		Secret:    inv2.Secret,
		Name:      "BAD NAME\x1b[31m" + strings.Repeat("x", 200),
		PublicKey: base64.StdEncoding.EncodeToString(kA.Public),
		Commit:    hex.EncodeToString(cSum[:]),
	})
	badNameLine, _ := readLineLimited(tcBadName, maxJoinBytes)
	_ = tcBadName.Close()
	var badNameMsg joinNonceMsg
	if decodeStrictJSON(badNameLine, &badNameMsg) != nil || badNameMsg.Error != ErrInviteRefused.Error() {
		t.Fatalf("invalid name not refused: %q", string(badNameLine))
	}
	// Invite inv2 must STILL be unburned after invalid-name rejection (used below for tamper-nonce check).
	tc2, err := tls.Dial("tcp", env.addr, pinnedHubConfig(inv2.Fingerprint, ALPNJoin, &kA.Cert))
	if err != nil {
		t.Fatal(err)
	}
	nw := make([]byte, 32)
	_, _ = rand.Read(nw)
	c2 := sha256.Sum256(nw)
	_ = writeJSONLine(tc2, joinRequest{
		Secret:    inv2.Secret,
		Name:      "tamper-nonce",
		PublicKey: base64.StdEncoding.EncodeToString(kA.Public),
		Commit:    hex.EncodeToString(c2[:]),
	})
	if _, err := readLineLimited(tc2, maxJoinBytes); err != nil {
		t.Fatal(err)
	}
	nw[0] ^= 0xff // tamper revealed nonce!
	_ = writeJSONLine(tc2, joinNonceMsg{Nonce: base64.StdEncoding.EncodeToString(nw)})
	_, _ = readLineLimited(tc2, maxJoinBytes)
	_ = tc2.Close()
	pend, _ := env.store.Pending(now)
	for _, p := range pend {
		if p.Name == "tamper-nonce" {
			t.Fatal("tampered nonce created a pending entry")
		}
	}
}

// TestGuardAttackALPNAndSessionTickets tests multi/unknown/old ALPN and wrong cert types,
// disabled TLS session tickets, and removal of sparequeue-join-1.
func TestGuardAttackALPNAndSessionTickets(t *testing.T) {
	env := startTestHub(t, nil)
	now := *env.now.Load()
	tok, _, _, err := env.store.CreateInvite("w-p2", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	wDir := filepath.Join(shortDir(t), "w")
	if _, err := joinAndApprove(t.Context(), env.store, nil, now, wDir, tok, ""); err != nil {
		t.Fatal(err)
	}
	ws, _ := Open(wDir)
	_, wKey, err := ws.loadWorkerIdentity()
	if err != nil {
		t.Fatal(err)
	}

	// Open a fresh invite so ALPNJoin would otherwise be accepted.
	_, _, _, _ = env.store.CreateInvite("w-open", nil, now)

	// Multiple ALPNs, old sparequeue-join-1, unknown ALPN, missing client cert, and ECDSA cert all refused.
	ecdsaCert := makeECDSACert(t)
	cases := []struct {
		name   string
		protos []string
		certs  []tls.Certificate
	}{
		{"multi-alpn", []string{ALPNJoin, ALPNWorker}, []tls.Certificate{wKey.Cert}},
		{"old-join-1", []string{"sparequeue-join-1"}, []tls.Certificate{wKey.Cert}},
		{"unknown-alpn", []string{"sparequeue-evil-1"}, []tls.Certificate{wKey.Cert}},
		{"join-no-client-cert", []string{ALPNJoin}, nil},
		{"join-ecdsa-cert", []string{ALPNJoin}, []tls.Certificate{ecdsaCert}},
		{"pending-ecdsa-cert", []string{ALPNPending}, []tls.Certificate{ecdsaCert}},
		{"worker-ecdsa-cert", []string{ALPNWorker}, []tls.Certificate{ecdsaCert}},
	}
	for _, tc := range cases {
		conn, err := tls.Dial("tcp", env.addr, &tls.Config{
			MinVersion:         tls.VersionTLS13,
			MaxVersion:         tls.VersionTLS13,
			NextProtos:         tc.protos,
			Certificates:       tc.certs,
			InsecureSkipVerify: true,
		})
		if err == nil {
			buf := make([]byte, 32)
			n, rerr := conn.Read(buf)
			_ = conn.Close()
			if rerr == nil || n > 0 {
				t.Fatalf("case %s unexpectedly succeeded: n=%d err=%v", tc.name, n, rerr)
			}
		}
	}

	// TLS 1.3 session ticket resumption must NOT bypass VerifyPeerCertificate after removal.
	refreshTok, _, _, err := env.store.CreateInvite("", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	refreshInv, err := ParseInvite(refreshTok)
	if err != nil {
		t.Fatal(err)
	}
	cache := tls.NewLRUClientSessionCache(16)
	hubKey, _ := env.store.HubKey()
	cfg := pinnedHubConfig(hubKey.Fingerprint, alpnRefresh, &wKey.Cert)
	cfg.ClientSessionCache = cache
	cfg.ServerName = "sparequeue-hub"

	c1, err := tls.Dial("tcp", env.addr, cfg)
	if err != nil {
		t.Fatalf("enrolled refresh dial: %v", err)
	}
	if err := writeJSONLine(c1, refreshRequest{Secret: refreshInv.Secret}); err != nil {
		t.Fatalf("enrolled refresh write: %v", err)
	}
	var ack [1]byte
	if _, err := c1.Read(ack[:]); err != nil || ack[0] != 1 {
		t.Fatalf("enrolled refresh ack: %v %v", ack, err)
	}
	_ = c1.Close()

	// Remove the worker, then attempt reconnect reusing the same ClientSessionCache.
	if _, err := env.store.RemoveWorker("w-p2"); err != nil {
		t.Fatal(err)
	}
	c2, err := tls.Dial("tcp", env.addr, cfg)
	if err == nil {
		if c2.ConnectionState().DidResume {
			_ = c2.Close()
			t.Fatal("TLS session resumed after worker removal")
		}
		n, rerr := c2.Read(ack[:])
		_ = c2.Close()
		if rerr == nil || n > 0 {
			t.Fatalf("removed worker succeeded via session cache: n=%d err=%v", n, rerr)
		}
	}
}
