package hub

import (
	"context"
	"github.com/ostermayer/sparequeue/internal/pool"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

func TestNetworkReturns(t *testing.T) {
	h := testHub(t, "one")
	h.Out = &syncBuffer{}
	store, err := pool.Open(h.Paths.State)
	if err != nil {
		t.Fatal(err)
	}
	addr := reservePort(t)
	if err = store.SetListen(addr, false); err != nil {
		t.Fatal(err)
	}
	var online atomic.Bool
	var attempts atomic.Int32
	l := &poolListener{address: addr}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		l.run(ctx, &pool.Server{Store: store}, func(string) bool { attempts.Add(1); return online.Load() }, 20*time.Millisecond)
	}()
	defer func() { stop(); <-done }()
	waitFor(t, "waiting", func() bool { return attempts.Load() > 0 && !l.active.Load() })
	for _, up := range []bool{true, false, true} {
		online.Store(up)
		waitFor(t, "listener", func() bool { return l.active.Load() == up })
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if conn != nil {
			conn.Close()
		}
		if (err == nil) != up {
			t.Fatal(up, err)
		}
	}
}
