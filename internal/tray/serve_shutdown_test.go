package tray

import (
	"bufio"
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

func TestServeWaitsForPollAndReaderBeforeReturning(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()

	go func() {
		r := bufio.NewReader(serverConn)
		_, _ = r.ReadSlice('\n')
		_, _ = serverConn.Write([]byte("OK 1\r\n"))
		_, _ = r.ReadSlice('\n')
		var s uint32
		next := func() uint32 { s++; return s }
		for {
			m, err := readMessage(r)
			if err != nil {
				return
			}
			switch m.member {
			case "Hello":
				rep := message{kind: 2, reply: m.serial, sig: "s"}
				rep.body.str(":1.1")
				_, _ = serverConn.Write(rep.frame(next()))
			case "RequestName":
				rep := message{kind: 2, reply: m.serial, sig: "u"}
				rep.body.u(1)
				_, _ = serverConn.Write(rep.frame(next()))
			case "AddMatch":
				rep := message{kind: 2, reply: m.serial}
				_, _ = serverConn.Write(rep.frame(next()))
			case "NameHasOwner":
				rep := message{kind: 2, reply: m.serial, sig: "u"}
				rep.body.u(0)
				_, _ = serverConn.Write(rep.frame(next()))
			}
		}
	}()

	inRead := make(chan struct{}, 1)
	var pollExited atomic.Bool
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, clientConn, Source{
			Read: func(rctx context.Context, _ bool) View {
				select {
				case inRead <- struct{}{}:
				default:
				}
				<-rctx.Done()
				time.Sleep(60 * time.Millisecond)
				pollExited.Store(true)
				return View{}
			},
		})
	}()

	select {
	case <-inRead:
	case <-time.After(2 * time.Second):
		t.Fatal("poll never entered Read")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("serve did not exit after cancel")
	}
	if !pollExited.Load() {
		t.Fatal("serve returned before poll goroutine finished")
	}
}
