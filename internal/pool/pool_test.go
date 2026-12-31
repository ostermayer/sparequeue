package pool

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/transport"
)

func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sqp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

type testHubEnv struct {
	stateDir string
	runDir   string
	store    *Store
	server   *Server
	addr     string
	now      atomic.Pointer[time.Time]
	stop     func()
}

func startTestHub(t *testing.T, reserved []string) *testHubEnv {
	t.Helper()
	base := shortDir(t)
	stateDir := filepath.Join(base, "state")
	runDir := filepath.Join(base, "run")
	store, err := Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	if err := store.SetListen(addr, false); err != nil {
		t.Fatal(err)
	}
	env := &testHubEnv{stateDir: stateDir, runDir: runDir, store: store, addr: addr}
	start := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	env.now.Store(&start)
	env.server = &Server{
		Store:            store,
		Reserved:         func() []string { return reserved },
		Socket:           func(name string) string { return filepath.Join(runDir, "workers", name+".sock") },
		Now:              func() time.Time { return *env.now.Load() },
		HandshakeTimeout: 250 * time.Millisecond,
		JoinTimeout:      250 * time.Millisecond,
		MaxPreAuth:       4,
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var serveErr error
	go func() {
		defer close(done)
		serveErr = env.server.Serve(ctx, listener)
	}()
	var once sync.Once
	env.stop = func() {
		once.Do(func() {
			cancel()
			<-done
			if serveErr != nil {
				t.Errorf("server.Serve: %v", serveErr)
			}
		})
	}
	t.Cleanup(env.stop)
	return env
}

func waitSocket(t *testing.T, path string) {
	t.Helper()
	for range 200 {
		if c, err := net.Dial("unix", path); err == nil {
			c.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("socket %s did not appear", path)
}

func TestValidateListenAddress(t *testing.T) {
	good := []string{"127.0.0.1:7429", "10.0.0.5:7429", "192.168.1.10:7429", "100.64.0.1:7429", "[fd00::1]:7429"}
	for _, addr := range good {
		if _, isPublic, err := ValidateListen(addr, false, false); err != nil || isPublic {
			t.Errorf("expected private %s, got public=%t err=%v", addr, isPublic, err)
		}
	}
	needPublic := []string{"0.0.0.0:7429", "[::]:7429", "198.51.100.10:7429", ":7429"}
	for _, addr := range needPublic {
		if _, _, err := ValidateListen(addr, false, false); err == nil {
			t.Errorf("expected error without --public for %s", addr)
		}
		if _, isPublic, err := ValidateListen(addr, true, false); err != nil || !isPublic {
			t.Errorf("expected success with --public for %s, got public=%t err=%v", addr, isPublic, err)
		}
	}
}

func TestJoinOfferAndRestartBothSides(t *testing.T) {
	env := startTestHub(t, []string{"static-1"})
	var pendingName atomic.Value
	env.server.OnPending = func(p PendingSummary) { pendingName.Store(p.Name) }

	token, _, _, err := env.store.CreateInvite("worker-1", []string{"static-1"}, *env.now.Load())
	if err != nil {
		t.Fatal(err)
	}
	// Hub must store only a hash of the secret, never the secret itself.
	inv, err := ParseInvite(token)
	if err != nil {
		t.Fatal(err)
	}
	rawHubJSON, err := os.ReadFile(filepath.Join(env.stateDir, "pool", "hub.json"))
	if err != nil || strings.Contains(string(rawHubJSON), inv.Secret) {
		t.Fatalf("hub.json read err=%v or leaked secret", err)
	}

	workerState := filepath.Join(shortDir(t), "wstate")
	joined, err := joinAndApprove(t.Context(), env.store, []string{"static-1"}, *env.now.Load(), workerState, token, "ignored-name")
	if err != nil {
		t.Fatal(err)
	}
	if joined.WorkerName != "worker-1" || pendingName.Load() != "worker-1" {
		t.Fatalf("joined=%+v callback=%v", joined, pendingName.Load())
	}

	// Reusing the same invite must fail with ErrInviteUsed.
	worker2State := filepath.Join(shortDir(t), "wstate2")
	if _, err := StartJoin(t.Context(), worker2State, token, "worker-2"); err == nil {
		t.Fatal("used invite succeeded")
	}

	// Worker offers its handler over mutual TLS and serves HTTP/2 requests.
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"model":"local","state":"ready","path":%q}`, r.URL.Path)
	})
	wCtx, wCancel := context.WithCancel(context.Background())
	wDone := make(chan error, 1)
	go func() { wDone <- OfferOverTLS(wCtx, workerState, handler) }()

	sock := filepath.Join(env.runDir, "workers", "worker-1.sock")
	waitSocket(t, sock)
	resp, err := transport.Client(sock).Get("http://worker/status")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"model":"local"`) {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}

	// Restart BOTH worker and hub, keeping only disk state.
	wCancel()
	<-wDone
	env.stop()

	reopened, err := Open(env.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	listener2 := listenAgain(t, env.addr)
	srv2 := &Server{
		Store:  reopened,
		Socket: func(name string) string { return filepath.Join(env.runDir, "workers", name+".sock") },
	}
	hCtx, hCancel := context.WithCancel(context.Background())
	defer hCancel()
	go func() { _ = srv2.Serve(hCtx, listener2) }()

	wCtx2, wCancel2 := context.WithCancel(context.Background())
	defer wCancel2()
	go func() { _ = OfferOverTLS(wCtx2, workerState, handler) }()
	waitSocket(t, sock)
	resp2, err := transport.Client(sock).Get("http://worker/status")
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("after restart: %d", resp2.StatusCode)
	}
}

func TestTwoWorkersOneInviteAtOnce(t *testing.T) {
	env := startTestHub(t, nil)
	token, _, _, err := env.store.CreateInvite("", nil, *env.now.Load())
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	var wins atomic.Int32
	for i := range 2 {
		wg.Go(func() {
			state := filepath.Join(shortDir(t), fmt.Sprintf("w%d", i))
			<-start
			if _, err := StartJoin(t.Context(), state, token, fmt.Sprintf("worker-%d", i+1)); err == nil {
				wins.Add(1)
			}
		})
	}
	close(start)
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("want exactly 1 winner, got %d", wins.Load())
	}
}

func TestRemovedWorkerDisconnectedAndRejected(t *testing.T) {
	env := startTestHub(t, nil)
	token, _, _, err := env.store.CreateInvite("worker-1", nil, *env.now.Load())
	if err != nil {
		t.Fatal(err)
	}
	workerState := filepath.Join(shortDir(t), "w")
	if _, err := joinAndApprove(t.Context(), env.store, nil, *env.now.Load(), workerState, token, ""); err != nil {
		t.Fatal(err)
	}
	offerErr := make(chan error, 1)
	go func() {
		offerErr <- OfferOverTLS(t.Context(), workerState, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
	}()
	sock := filepath.Join(env.runDir, "workers", "worker-1.sock")
	waitSocket(t, sock)

	removed, err := env.store.RemoveWorker("worker-1")
	if err != nil || !removed {
		t.Fatalf("removed=%t err=%v", removed, err)
	}
	env.server.Disconnect("worker-1")

	select {
	case <-offerErr:
	case <-time.After(3 * time.Second):
		t.Fatal("removed worker was not disconnected")
	}
	// Reconnect must fail TLS authentication.
	if err := OfferOverTLS(t.Context(), workerState, http.NotFoundHandler()); err == nil {
		t.Fatal("removed worker reconnected")
	}
}

func TestNeverReplaceExistingWorkerName(t *testing.T) {
	env := startTestHub(t, []string{"static-1"})
	if _, _, _, err := env.store.CreateInvite("static-1", []string{"static-1"}, *env.now.Load()); err == nil {
		t.Fatal("invite allowed static worker name")
	}
	token, _, _, err := env.store.CreateInvite("", []string{"static-1"}, *env.now.Load())
	if err != nil {
		t.Fatal(err)
	}
	// An unnamed invite keeps the original name reserved.
	if j, err := joinAndApprove(t.Context(), env.store, []string{"static-1"}, *env.now.Load(), filepath.Join(shortDir(t), "w1"), token, "static-1"); err != nil || j.WorkerName != "static-1-2" {
		t.Fatal("join replaced static worker name", j, err)
	}
	// Enroll worker-1, then try joining another worker with the same name.
	token2, _, _, err := env.store.CreateInvite("", []string{"static-1"}, *env.now.Load())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := joinAndApprove(t.Context(), env.store, []string{"static-1"}, *env.now.Load(), filepath.Join(shortDir(t), "w2"), token2, "worker-1"); err != nil {
		t.Fatal(err)
	}
	token3, _, _, err := env.store.CreateInvite("", []string{"static-1"}, *env.now.Load())
	if err != nil {
		t.Fatal(err)
	}
	if j, err := joinAndApprove(t.Context(), env.store, []string{"static-1"}, *env.now.Load(), filepath.Join(shortDir(t), "w3"), token3, "worker-1"); err != nil || j.WorkerName != "worker-1-2" {
		t.Fatal("join replaced enrolled worker name", j, err)
	}
}
