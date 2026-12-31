package tray

import (
	"bufio"
	"context"
	"encoding/binary"
	"net"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestTrayDisablesClearNowOnError(t *testing.T) {
	items := historyItems(HistoryView{Enabled: true, IsHub: true, Err: "damaged settings"})
	for _, it := range items {
		if it.Action == "history_clear" {
			t.Fatalf("historyItems offered Clear Now button despite preview error: %+v", it)
		}
	}
}

func TestTrayNotVisibleOnRegistrationError(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()

	go func() {
		r := bufio.NewReader(serverConn)
		// Auth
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
				rep.body.u(1) // watcher owns its name
				_, _ = serverConn.Write(rep.frame(next()))
			case "RegisterStatusNotifierItem":
				// Watcher rejects registration with a D-Bus Error!
				rep := message{kind: 3, reply: m.serial, failure: "org.freedesktop.DBus.Error.Failed", sig: "s"}
				rep.body.str("registration refused")
				_, _ = serverConn.Write(rep.frame(next()))
			}
		}
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	var sawVisible atomic.Bool
	_ = serve(ctx, clientConn, Source{
		Read: func(_ context.Context, visible bool) View {
			if visible {
				sawVisible.Store(true)
			}
			return View{}
		},
	})
	if sawVisible.Load() {
		t.Fatal("tray reported visible=true even though RegisterStatusNotifierItem returned an error")
	}
}

func TestEventGroupDispatchesAllClicksAndReportsFailures(t *testing.T) {
	var l layout
	l.update(View{Hub: true})
	// Find two enabled leaf buttons in the index.
	var ids []uint32
	for id, it := range l.index {
		if id != 0 && it.Action != "" {
			ids = append(ids, id)
			if len(ids) == 2 {
				break
			}
		}
	}
	if len(ids) != 2 {
		t.Fatalf("expected 2 clickable items, got %d", len(ids))
	}
	var req message
	req.kind = 1
	req.member = "EventGroup"
	req.sig = "a(isvu)"
	req.order = binary.LittleEndian
	req.body.array(8, func() {
		for _, id := range []uint32{ids[0], 99999, ids[1]} {
			req.body.align(8)
			req.body.u(id)
			req.body.str("clicked")
			req.body.sig("i")
			req.body.u(0)
			req.body.u(0)
		}
	})
	actions := make(chan Item, 16)
	var reply message
	if ok := l.call(req, &reply, actions); !ok {
		t.Fatal("EventGroup call returned false")
	}
	if len(actions) != 2 {
		t.Fatalf("dispatched %d actions, want 2", len(actions))
	}
	a1, a2 := <-actions, <-actions
	if a1.id != ids[0] || a2.id != ids[1] {
		t.Fatalf("dispatched order=(%d,%d), want (%d,%d)", a1.id, a2.id, ids[0], ids[1])
	}
	reply.order = binary.LittleEndian
	rr := reply.read()
	failed := rr.ids()
	if len(failed) != 1 || failed[0] != 99999 {
		t.Fatalf("failed IDs=%v, want [99999]", failed)
	}
	_ = strings.Contains
}

func TestTrayReconnectsAfterBusDisconnect(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var attempts atomic.Int32
	dial := func(context.Context) (net.Conn, error) {
		n := attempts.Add(1)
		c, s := net.Pipe()
		go func() {
			defer s.Close()
			r := bufio.NewReader(s)
			_, _ = r.ReadSlice('\n')
			_, _ = s.Write([]byte("OK 1\r\n"))
			_, _ = r.ReadSlice('\n')
			var ser uint32
			next := func() uint32 { ser++; return ser }
			for {
				m, err := readMessage(r)
				if err != nil {
					return
				}
				switch m.member {
				case "Hello":
					rep := message{kind: 2, reply: m.serial, sig: "s"}
					rep.body.str(":1.1")
					_, _ = s.Write(rep.frame(next()))
				case "RequestName":
					rep := message{kind: 2, reply: m.serial, sig: "u"}
					rep.body.u(1)
					_, _ = s.Write(rep.frame(next()))
				case "AddMatch":
					rep := message{kind: 2, reply: m.serial}
					_, _ = s.Write(rep.frame(next()))
				case "NameHasOwner":
					rep := message{kind: 2, reply: m.serial, sig: "u"}
					rep.body.u(1)
					_, _ = s.Write(rep.frame(next()))
				case "RegisterStatusNotifierItem":
					rep := message{kind: 2, reply: m.serial}
					_, _ = s.Write(rep.frame(next()))
					if n == 1 {
						// Drop first bus connection to verify reconnect.
						return
					}
					cancel()
					return
				}
			}
		}()
		return c, nil
	}
	if err := runWithDial(ctx, dial, Source{Read: func(context.Context, bool) View { return View{} }}, 5*time.Millisecond, 50*time.Millisecond); err != nil {
		t.Fatalf("runWithDial: %v", err)
	}
	if got := attempts.Load(); got < 2 {
		t.Fatalf("reconnect attempts=%d, want >= 2", got)
	}
}

func TestTrayUsesOwnSingleInstanceNameAndPIDItemName(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()

	var requested []string
	var registered string
	done := make(chan struct{})
	go func() {
		defer close(done)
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
				requested = append(requested, m.read().str())
				rep := message{kind: 2, reply: m.serial, sig: "u"}
				rep.body.u(1)
				_, _ = serverConn.Write(rep.frame(next()))
			case "AddMatch":
				rep := message{kind: 2, reply: m.serial}
				_, _ = serverConn.Write(rep.frame(next()))
			case "NameHasOwner":
				rep := message{kind: 2, reply: m.serial, sig: "u"}
				rep.body.u(1)
				_, _ = serverConn.Write(rep.frame(next()))
			case "RegisterStatusNotifierItem":
				registered = m.read().str()
				rep := message{kind: 2, reply: m.serial}
				_, _ = serverConn.Write(rep.frame(next()))
				return
			}
		}
	}()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_ = serve(ctx, clientConn, Source{})
	<-done
	wantItem := name + "-" + strconv.Itoa(os.Getpid()) + "-1"
	if len(requested) < 2 || requested[0] != "ai.sparequeue.Tray" || requested[1] != wantItem {
		t.Fatalf("RequestName sequence = %v, want [ai.sparequeue.Tray %s]", requested, wantItem)
	}
	if registered != wantItem {
		t.Fatalf("RegisterStatusNotifierItem = %q, want %q", registered, wantItem)
	}
}
