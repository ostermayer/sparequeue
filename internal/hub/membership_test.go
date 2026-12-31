package hub

import (
	"context"
	"crypto/ed25519"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/pool"
)

func TestMembershipRequired(t *testing.T) {
	h := testHub(t)
	s, err := pool.Open(h.Paths.State)
	if err != nil {
		t.Fatal(err)
	}
	rt := &poolRuntime{store: s, server: &pool.Server{Store: s}, hub: h, board: newBoard(h.Config.Workers)}
	if allowed, _ := h.allowsModel("unknown", "m", rt); allowed {
		t.Error("unknown worker allowed")
	}
	if err := os.WriteFile(filepath.Join(h.Paths.State, "pool", "hub.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if allowed, _ := h.allowsModel("unknown", "m", rt); allowed {
		t.Error("read error allowed")
	}
	if rt.removeWorker("worker-1") == nil {
		t.Error("removed a static worker")
	}
}

func TestMembershipCollision(t *testing.T) {
	h := testHub(t)
	s, err := pool.Open(h.Paths.State)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SetListen(reservePort(t), false); err != nil {
		t.Fatal(err)
	}
	token, _, _, err := s.CreateInvite("worker-1", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	inv, err := pool.ParseInvite(token)
	if err != nil {
		t.Fatal(err)
	}
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	burned, err := s.BurnInvite(inv.Secret, "worker-1", "127.0.0.1", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AddPending(burned, "worker-1", "127.0.0.1", pub, "123456", nil, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.AcceptPending("worker-1", "123456", nil, now); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	ctx, cancel := context.WithCancel(t.Context())
	rt, err := h.startPool(ctx, newBoard(h.Config.Workers), &wg)
	cancel()
	if rt != nil {
		rt.close()
	}
	wg.Wait()
	if err == nil {
		t.Fatal("started with duplicate identities")
	}
}
