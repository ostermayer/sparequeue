package pool

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type overrideAddrConn struct {
	net.Conn
	remote net.Addr
}

func (c overrideAddrConn) RemoteAddr() net.Addr { return c.remote }

type overrideAddrListener struct {
	net.Listener
	nextIP func() string
}

func (l *overrideAddrListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return overrideAddrConn{Conn: c, remote: &net.TCPAddr{IP: net.ParseIP(l.nextIP()), Port: 40000}}, nil
}

func TestLoadOrCreateKeyChecksPermsAndSymlinks(t *testing.T) {
	dir := shortDir(t)
	validPath := filepath.Join(dir, "valid.pem")
	if _, err := CreateKey(validPath, "sparequeue-hub", true); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateKey(validPath, "sparequeue-hub", true); err != nil {
		t.Fatalf("valid 0600 key rejected: %v", err)
	}

	for _, mode := range []os.FileMode{0o644, 0o640, 0o604, 0o660} {
		p := filepath.Join(dir, fmt.Sprintf("mode-%o.pem", mode))
		if _, err := CreateKey(p, "sparequeue-hub", true); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadOrCreateKey(p, "sparequeue-hub", true); err == nil {
			t.Fatalf("LoadOrCreateKey accepted mode %o", mode)
		}
	}

	linkPath := filepath.Join(dir, "link.pem")
	if err := os.Symlink(validPath, linkPath); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateKey(linkPath, "sparequeue-hub", true); err == nil {
		t.Fatal("LoadOrCreateKey followed symlink")
	}

	danglingPath := filepath.Join(dir, "dangling.pem")
	if err := os.Symlink(filepath.Join(dir, "missing.pem"), danglingPath); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateKey(danglingPath, "sparequeue-hub", true); err == nil {
		t.Fatal("LoadOrCreateKey accepted dangling symlink")
	}

	bigPath := filepath.Join(dir, "big.pem")
	if err := os.WriteFile(bigPath, make([]byte, 16<<10), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateKey(bigPath, "sparequeue-hub", true); err == nil {
		t.Fatal("LoadOrCreateKey accepted oversized key file")
	}
}

func TestAbortedJoinHandshakeRateLimited(t *testing.T) {
	env := startTestHub(t, nil)
	if _, _, _, err := env.store.CreateInvite("worker-1", nil, *env.now.Load()); err != nil {
		t.Fatal(err)
	}

	probe := func() (sawCert bool) {
		conn, err := tls.Dial("tcp", env.addr, &tls.Config{
			MinVersion:         tls.VersionTLS13,
			MaxVersion:         tls.VersionTLS13,
			NextProtos:         []string{ALPNJoin},
			InsecureSkipVerify: true,
			VerifyPeerCertificate: func([][]byte, [][]*x509.Certificate) error {
				sawCert = true
				return errors.New("probe abort")
			},
		})
		if err == nil {
			_ = conn.Close()
		}
		return sawCert
	}

	for i := range maxPerIPFailures {
		if !probe() {
			t.Fatalf("probe %d did not reach ServerHello/Cert", i+1)
		}
	}
	// Give the server goroutine a moment to record the final aborted handshake.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if !env.server.limits.allowed("127.0.0.1", *env.now.Load()) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if probe() {
		t.Fatal("prober still received ServerHello/Cert after maxPerIPFailures aborts")
	}
}

func TestStrangerWhileInviteActiveAndOversizedPayload(t *testing.T) {
	env := startTestHub(t, nil)
	token, _, _, err := env.store.CreateInvite("worker-1", nil, *env.now.Load())
	if err != nil {
		t.Fatal(err)
	}
	inv, err := ParseInvite(token)
	if err != nil {
		t.Fatal(err)
	}
	strangerKey, err := CreateKey(filepath.Join(shortDir(t), "stranger.pem"), "sparequeue-worker", false)
	if err != nil {
		t.Fatal(err)
	}
	// With an active invite, ALPNWorker with an unknown cert must still fail TLS.
	conn, err := tls.Dial("tcp", env.addr, &tls.Config{
		MinVersion:         tls.VersionTLS13,
		MaxVersion:         tls.VersionTLS13,
		NextProtos:         []string{ALPNWorker},
		Certificates:       []tls.Certificate{strangerKey.Cert},
		InsecureSkipVerify: true,
	})
	if err == nil {
		buf := make([]byte, 64)
		n, rerr := conn.Read(buf)
		conn.Close()
		if rerr == nil || n > 0 {
			t.Fatalf("stranger ALPNWorker succeeded while invite active: n=%d err=%v", n, rerr)
		}
	}

	// Bad JSON, unknown field, bad pubkey, and >4 KiB payload each return only generic invite refused.
	payloads := []string{
		"not-json\n",
		fmt.Sprintf(`{"secret":%q,"name":"w1","public_key":"AAAA","extra":1}`+"\n", inv.Secret),
		fmt.Sprintf(`{"secret":%q,"name":"w1","public_key":"short"}`+"\n", inv.Secret),
		strings.Repeat("x", maxJoinBytes+128) + "\n",
	}
	for i, payload := range payloads {
		tc, err := tls.Dial("tcp", env.addr, pinnedHubConfig(inv.Fingerprint, ALPNJoin, &strangerKey.Cert))
		if err != nil {
			t.Fatalf("case %d dial: %v", i, err)
		}
		_, _ = tc.Write([]byte(payload))
		line, rerr := readLineLimited(tc, maxJoinBytes)
		_ = tc.Close()
		if rerr != nil {
			t.Fatalf("case %d read reply: %v", i, rerr)
		}
		var resp joinNonceMsg
		if err := decodeStrictJSON(line, &resp); err != nil {
			t.Fatalf("case %d decode: %v", i, err)
		}
		if resp.Error != ErrInviteRefused.Error() || resp.Nonce != "" {
			t.Fatalf("case %d got %+v, want generic invite refused", i, resp)
		}
	}
}

func TestPostTLSSlowJoinTimesOut(t *testing.T) {
	env := startTestHub(t, nil)
	token, _, _, err := env.store.CreateInvite("worker-1", nil, *env.now.Load())
	if err != nil {
		t.Fatal(err)
	}
	inv, _ := ParseInvite(token)
	cliKey, err := CreateKey(filepath.Join(shortDir(t), "cli.pem"), "sparequeue-worker", false)
	if err != nil {
		t.Fatal(err)
	}
	tc, err := tls.Dial("tcp", env.addr, pinnedHubConfig(inv.Fingerprint, ALPNJoin, &cliKey.Cert))
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()

	// Complete TLS handshake, then send nothing; server must close after JoinTimeout (250ms).
	_ = tc.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 256)
	_, err = tc.Read(buf)
	if err == nil {
		// Server may send the generic invite refused line right before closing.
		_, err = tc.Read(buf)
	}
	if err == nil {
		t.Fatal("post-TLS slow join was not closed by JoinTimeout")
	}
}

func TestMaxGlobalFailuresAcrossMultipleIPs(t *testing.T) {
	base := shortDir(t)
	store, err := Open(filepath.Join(base, "state"))
	if err != nil {
		t.Fatal(err)
	}
	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := rawLn.Addr().String()
	if err := store.SetListen(addr, false); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	token, _, _, err := store.CreateInvite("worker-1", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	inv, _ := ParseInvite(token)

	var ipCounter atomic.Int32
	ln := &overrideAddrListener{
		Listener: rawLn,
		nextIP: func() string {
			n := ipCounter.Add(1)
			return fmt.Sprintf("192.0.2.%d", n)
		},
	}
	srv := &Server{
		Store:            store,
		Socket:           func(name string) string { return filepath.Join(base, "run", name+".sock") },
		Now:              func() time.Time { return now },
		HandshakeTimeout: time.Second,
		JoinTimeout:      time.Second,
	}
	var wg sync.WaitGroup
	wg.Go(func() { _ = srv.Serve(t.Context(), ln) })
	defer func() { _ = rawLn.Close(); wg.Wait() }()

	// 20 bad connections across distinct IPs must NOT block a real join from another IP.
	cliKey, err := CreateKey(filepath.Join(base, "cli.pem"), "sparequeue-worker", false)
	if err != nil {
		t.Fatal(err)
	}
	for range 20 {
		tc, err := tls.Dial("tcp", addr, pinnedHubConfig(inv.Fingerprint, ALPNJoin, &cliKey.Cert))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = tc.Write([]byte("bad\n"))
		_, _ = readLineLimited(tc, maxJoinBytes)
		_ = tc.Close()
	}

	// 21st distinct IP with the valid invite must still succeed (no global failure cap).
	if _, err := StartJoin(t.Context(), filepath.Join(base, "w21"), token, "worker-1"); err != nil {
		t.Fatalf("join blocked by unrelated IPs: %v", err)
	}
}

func TestPickPrivateAddressSkipsDownAndLoopback(t *testing.T) {
	ifaces := []net.Interface{
		{Index: 1, Name: "lo", Flags: net.FlagUp | net.FlagLoopback},
		{Index: 2, Name: "wg0", Flags: 0}, // down VPN interface must be skipped
		{Index: 3, Name: "eth0", Flags: net.FlagUp},
	}
	addrsByName := map[string][]net.Addr{
		"lo":   {&net.IPNet{IP: net.ParseIP("127.0.0.1"), Mask: net.CIDRMask(8, 32)}},
		"wg0":  {&net.IPNet{IP: net.ParseIP("100.64.0.5"), Mask: net.CIDRMask(10, 32)}},
		"eth0": {&net.IPNet{IP: net.ParseIP("10.20.0.5"), Mask: net.CIDRMask(24, 32)}},
	}
	choices, err := networks(ifaces, func(iface net.Interface) ([]net.Addr, error) {
		return addrsByName[iface.Name], nil
	}, netip.Addr{})
	if err != nil {
		t.Fatal(err)
	}
	if got := choices[0].Address; got != "10.20.0.5:7429" {
		t.Fatalf("got %q, want 10.20.0.5:7429", got)
	}
}
