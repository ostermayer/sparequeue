package worker

import (
	"context"
	"net"
	"os"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/pool"
)

func TestSlowJoinLeavesControlResponsive(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s, err := pool.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SetListen(ln.Addr().String(), false); err != nil {
		t.Fatal(err)
	}
	inv, _, _, err := s.CreateInvite("one", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	d, err := os.MkdirTemp("", "j")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(d)
	p := config.Paths{State: d, Run: d}
	w := Worker{Paths: p, Config: DefaultConfig(p)}
	done := make(chan error, 1)
	go func() { done <- w.Serve(ctx, false) }()
	defer func() { cancel(); <-done }()
	waitFor(t, func() bool { _, err := AskStatus(ctx, p); return err == nil })
	go Post(ctx, p, "/join", map[string]string{"invite": inv}, nil)
	ln.(*net.TCPListener).SetDeadline(time.Now().Add(3 * time.Second))
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	short, stop := context.WithTimeout(ctx, 500*time.Millisecond)
	defer stop()
	if _, err := AskStatus(short, p); err != nil {
		t.Fatal(err)
	}
	if err := Post(short, p, "/leave", nil, nil); err == nil {
		t.Error("allowed leave during join")
	}
}
