package pool

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/transport"
)

func TestRemovedDuringSlowHandshakeRefused(t *testing.T) {
	env := startTestHub(t, nil)
	token, _, _, err := env.store.CreateInvite("worker-1", nil, *env.now.Load())
	if err != nil {
		t.Fatal(err)
	}
	workerState := filepath.Join(shortDir(t), "w")
	if _, err := joinAndApprove(t.Context(), env.store, nil, *env.now.Load(), workerState, token, ""); err != nil {
		t.Fatal(err)
	}

	verified := make(chan struct{})
	proceed := make(chan struct{})
	env.server.beforeActivate = func() {
		close(verified)
		<-proceed
	}

	offerErr := make(chan error, 1)
	go func() {
		offerErr <- OfferOverTLS(t.Context(), workerState, http.NotFoundHandler())
	}()

	select {
	case <-verified:
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not reach post-verify handshake point")
	}

	// Remove worker and call Disconnect while handshake is paused before handleWorker activation.
	if removed, err := env.store.RemoveWorker("worker-1"); err != nil || !removed {
		t.Fatalf("RemoveWorker: removed=%t err=%v", removed, err)
	}
	env.server.Disconnect("worker-1")
	close(proceed)

	select {
	case err := <-offerErr:
		if err == nil {
			t.Fatal("removed worker OfferOverTLS exited without error")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("removed worker stayed connected after slow handshake")
	}

	sock := filepath.Join(env.runDir, "workers", "worker-1.sock")
	if _, err := os.Stat(sock); !os.IsNotExist(err) {
		t.Fatalf("removed worker bound socket %s (err=%v)", sock, err)
	}
}

func TestOldTeardownDoesNotDeleteNewActiveEntry(t *testing.T) {
	env := startTestHub(t, nil)
	token, _, _, err := env.store.CreateInvite("worker-1", nil, *env.now.Load())
	if err != nil {
		t.Fatal(err)
	}
	workerState := filepath.Join(shortDir(t), "w")
	if _, err := joinAndApprove(t.Context(), env.store, nil, *env.now.Load(), workerState, token, ""); err != nil {
		t.Fatal(err)
	}

	var first atomic.Bool
	teardownPaused := make(chan struct{})
	allowTeardown := make(chan struct{})
	teardownDone := make(chan struct{})
	env.server.onWorkerCleanup = func(cleanup func()) {
		if first.CompareAndSwap(false, true) {
			close(teardownPaused)
			<-allowTeardown
			cleanup()
			close(teardownDone)
			return
		}
		cleanup()
	}

	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "ok")
	})
	offer1Done := make(chan error, 1)
	go func() { offer1Done <- OfferOverTLS(t.Context(), workerState, okHandler) }()

	sock := filepath.Join(env.runDir, "workers", "worker-1.sock")
	waitSocket(t, sock)

	// Disconnect connection 1; its cleanup pauses right before deleting s.active["worker-1"].
	env.server.Disconnect("worker-1")
	select {
	case <-teardownPaused:
	case <-time.After(3 * time.Second):
		t.Fatal("first connection did not enter teardown")
	}

	// Start connection 2 with the same name and verify it is active and serving.
	offer2Done := make(chan error, 1)
	go func() { offer2Done <- OfferOverTLS(t.Context(), workerState, okHandler) }()
	waitSocket(t, sock)
	resp, err := transport.Client(sock).Get("http://worker/status")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()

	// Now let connection 1 finish teardown while connection 2 is active.
	close(allowTeardown)
	select {
	case <-teardownDone:
	case <-time.After(3 * time.Second):
		t.Fatal("first connection teardown did not complete")
	}

	// A later Disconnect("worker-1") must still cut connection 2.
	env.server.Disconnect("worker-1")
	select {
	case <-offer2Done:
	case <-time.After(3 * time.Second):
		t.Fatal("Disconnect did not cut connection 2 after old teardown finished")
	}
	<-offer1Done
}

func TestRateLimiterBoundedAndDeletesExpired(t *testing.T) {
	var l failureLimiter
	t0 := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	// Record one failure so perIP is initialized, then probe 3,000 distinct IPs via allowed().
	l.recordFailure("192.0.2.1", t0)
	for i := range 3000 {
		ip := fmt.Sprintf("198.51.%d.%d", i/256, i%256)
		if !l.allowed(ip, t0) {
			t.Fatalf("unexpected disallow for unseen IP %s", ip)
		}
	}
	if got := len(l.perIP); got != 1 {
		t.Fatalf("allowed() inserted absent IPs: len(perIP)=%d, want 1", got)
	}

	// Expired entry must be deleted on allowed().
	tExpired := t0.Add(rateWindow + time.Second)
	if !l.allowed("192.0.2.1", tExpired) {
		t.Fatal("expected allowed after rateWindow")
	}
	if got := len(l.perIP); got != 0 {
		t.Fatalf("expired IP was not deleted: len(perIP)=%d", got)
	}

	// Failures from >maxTrackedIPs distinct IPs stay bounded, evicting oldest-recent first.
	t1 := tExpired.Add(time.Minute)
	for i := range maxTrackedIPs + 250 {
		ip := fmt.Sprintf("203.0.%d.%d", i/256, i%256)
		l.recordFailure(ip, t1.Add(time.Duration(i)*time.Millisecond))
		if len(l.perIP) > maxTrackedIPs {
			t.Fatalf("len(perIP)=%d exceeded maxTrackedIPs=%d", len(l.perIP), maxTrackedIPs)
		}
	}
	if _, keptOldest := l.perIP["203.0.0.0"]; keptOldest {
		t.Fatal("oldest-recent IP was not evicted at cap")
	}
	newest := fmt.Sprintf("203.0.%d.%d", (maxTrackedIPs+249)/256, (maxTrackedIPs+249)%256)
	if _, keptNewest := l.perIP[newest]; !keptNewest {
		t.Fatalf("newest IP %s was evicted", newest)
	}
	// When all tracked entries expire, recording one new failure prunes them all first.
	l.recordFailure("203.0.113.9", t1.Add(rateWindow+time.Minute))
	if got := len(l.perIP); got != 1 {
		t.Fatalf("expired entries not pruned before cap: len(perIP)=%d, want 1", got)
	}
}

func TestPerIPPreAuthDoesNotStarveOtherIPs(t *testing.T) {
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

	var currentIP atomic.Value
	currentIP.Store("192.0.2.20")
	ln := &overrideAddrListener{
		Listener: rawLn,
		nextIP:   func() string { return currentIP.Load().(string) },
	}
	srv := &Server{
		Store:            store,
		Socket:           func(name string) string { return filepath.Join(base, "run", name+".sock") },
		Now:              func() time.Time { return now },
		HandshakeTimeout: 2 * time.Second,
		JoinTimeout:      time.Second,
		MaxPreAuth:       4,
	}
	var wg sync.WaitGroup
	wg.Go(func() { _ = srv.Serve(t.Context(), ln) })
	defer func() { _ = rawLn.Close(); wg.Wait() }()

	workerState := filepath.Join(base, "w")
	if _, err := joinAndApprove(t.Context(), store, nil, now, workerState, token, ""); err != nil {
		t.Fatal(err)
	}

	// Attacker IP opens 4 silent TCP sockets; only maxPerIPPreAuth (2) can hold pre-auth slots.
	currentIP.Store("192.0.2.10")
	var slow []net.Conn
	for range 4 {
		c, err := net.DialTimeout("tcp", addr, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		slow = append(slow, c)
	}
	defer func() {
		for _, c := range slow {
			c.Close()
		}
	}()
	// Excess sockets from 192.0.2.10 must be closed quickly while 2 slots remain for other IPs.
	closedFast := 0
	for _, c := range slow {
		_ = c.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
		buf := make([]byte, 1)
		if _, err := c.Read(buf); err != nil {
			if ne, ok := err.(net.Error); !ok || !ne.Timeout() {
				closedFast++
			}
		}
	}
	if closedFast < 2 {
		t.Fatalf("expected at least 2 excess attacker sockets closed immediately, got %d", closedFast)
	}

	// While attacker holds 2 slow slots, enrolled worker from 192.0.2.20 must connect immediately.
	currentIP.Store("192.0.2.20")
	wCtx, wCancel := context.WithCancel(context.Background())
	defer wCancel()
	go func() {
		_ = OfferOverTLS(wCtx, workerState, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, "ok")
		}))
	}()
	sock := filepath.Join(base, "run", "worker-1.sock")
	waitSocket(t, sock)
	resp, err := transport.Client(sock).Get("http://worker/status")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("worker from other IP failed: %d", resp.StatusCode)
	}
}
