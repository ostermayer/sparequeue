package pool

import (
	"crypto/tls"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestExpiredWrongAndCutInvites(t *testing.T) {
	env := startTestHub(t, nil)
	token, _, _, err := env.store.CreateInvite("worker-1", nil, *env.now.Load())
	if err != nil {
		t.Fatal(err)
	}
	// Cut (truncated) invite fails parsing before dialing.
	if _, err := StartJoin(t.Context(), filepath.Join(shortDir(t), "wcut"), token[:len(token)/2], ""); err == nil {
		t.Fatal("cut invite succeeded")
	}
	// Wrong secret is refused.
	inv, err := ParseInvite(token)
	if err != nil {
		t.Fatal(err)
	}
	wrongSecret, _, _ := NewSecret()
	badToken, err := EncodeInvite(Invite{Address: inv.Address, Fingerprint: inv.Fingerprint, Secret: wrongSecret})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := StartJoin(t.Context(), filepath.Join(shortDir(t), "wwrong"), badToken, "worker-1"); err == nil {
		t.Fatal("wrong secret succeeded")
	}
	// Expired invite fails even with the right secret.
	later := env.now.Load().Add(InviteLifetime + time.Second)
	env.now.Store(&later)
	if _, err := StartJoin(t.Context(), filepath.Join(shortDir(t), "wexp"), token, "worker-1"); err == nil {
		t.Fatal("expired invite succeeded")
	}
}

func TestFalseHubNeverReceivesSecret(t *testing.T) {
	base := shortDir(t)
	realKey, err := CreateKey(filepath.Join(base, "real.pem"), "sparequeue-hub", true)
	if err != nil {
		t.Fatal(err)
	}
	fakeKey, err := CreateKey(filepath.Join(base, "fake.pem"), "sparequeue-hub", true)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	var receivedBytes atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		raw, err := listener.Accept()
		if err != nil {
			return
		}
		defer raw.Close()
		tc := tls.Server(raw, &tls.Config{
			MinVersion:   tls.VersionTLS13,
			MaxVersion:   tls.VersionTLS13,
			Certificates: []tls.Certificate{fakeKey.Cert},
			NextProtos:   []string{ALPNJoin},
		})
		if err := tc.Handshake(); err != nil {
			return
		}
		buf := make([]byte, 64)
		n, _ := tc.Read(buf)
		receivedBytes.Add(int32(n))
	}()

	secret, _, _ := NewSecret()
	token, err := EncodeInvite(Invite{Address: listener.Addr().String(), Fingerprint: realKey.Fingerprint, Secret: secret})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := StartJoin(t.Context(), filepath.Join(base, "w"), token, "worker-1"); err == nil {
		t.Fatal("worker joined a false hub")
	}
	<-done
	if receivedBytes.Load() != 0 {
		t.Fatalf("false hub received %d application bytes", receivedBytes.Load())
	}
}

func TestStrangerGetsOnlyTLSError(t *testing.T) {
	env := startTestHub(t, nil)
	strangerKey, err := CreateKey(filepath.Join(shortDir(t), "stranger.pem"), "sparequeue-worker", false)
	if err != nil {
		t.Fatal(err)
	}
	// Without active invites, both ALPNWorker (unknown cert) and ALPNJoin must fail at TLS handshake.
	for _, alpn := range []string{ALPNWorker, ALPNJoin, "h2"} {
		conn, err := tls.Dial("tcp", env.addr, &tls.Config{
			MinVersion:         tls.VersionTLS13,
			MaxVersion:         tls.VersionTLS13,
			NextProtos:         []string{alpn},
			Certificates:       []tls.Certificate{strangerKey.Cert},
			InsecureSkipVerify: true,
		})
		if err == nil {
			// In TLS 1.3 server cert/client cert rejection can surface on the first Read.
			buf := make([]byte, 64)
			n, rerr := conn.Read(buf)
			conn.Close()
			if rerr == nil || n > 0 {
				t.Fatalf("stranger %s got data=%q err=%v", alpn, string(buf[:n]), rerr)
			}
		}
	}
}

func TestSlowClientAndFloodAreLimited(t *testing.T) {
	env := startTestHub(t, nil)
	token, _, _, err := env.store.CreateInvite("worker-1", nil, *env.now.Load())
	if err != nil {
		t.Fatal(err)
	}

	// Open slow raw TCP connections that send nothing; they must be closed quickly by HandshakeTimeout.
	var slowConns []net.Conn
	for range 12 {
		c, err := net.DialTimeout("tcp", env.addr, time.Second)
		if err == nil {
			slowConns = append(slowConns, c)
		}
	}
	defer func() {
		for _, c := range slowConns {
			c.Close()
		}
	}()
	// Wait for server HandshakeTimeout to close every slow connection, with a generous deadline.
	closed := 0
	for _, c := range slowConns {
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		buf := make([]byte, 1)
		if _, err := c.Read(buf); err != nil {
			closed++
		}
	}
	if closed != len(slowConns) {
		t.Fatalf("only %d/%d slow clients were closed", closed, len(slowConns))
	}

	// Flood with wrong secrets; after maxPerIPFailures (5), further attempts are refused at TLS and the invite is burned.
	inv, _ := ParseInvite(token)
	for range maxPerIPFailures {
		wrong, _, _ := NewSecret()
		bad, _ := EncodeInvite(Invite{Address: inv.Address, Fingerprint: inv.Fingerprint, Secret: wrong})
		_, _ = StartJoin(t.Context(), filepath.Join(shortDir(t), "wf"), bad, "worker-x")
	}
	// Concurrent flood of extra connections must not hang or wedge the server.
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			wrong, _, _ := NewSecret()
			bad, _ := EncodeInvite(Invite{Address: inv.Address, Fingerprint: inv.Fingerprint, Secret: wrong})
			_, _ = StartJoin(t.Context(), filepath.Join(shortDir(t), "wfc"), bad, "worker-x")
		})
	}
	wg.Wait()
	if _, err := StartJoin(t.Context(), filepath.Join(shortDir(t), "wafter"), token, "worker-1"); err == nil {
		t.Fatal("invite survived brute-force flood")
	} else if strings.Contains(err.Error(), "worker-1") {
		t.Fatalf("error leaked worker name: %v", err)
	}
}
