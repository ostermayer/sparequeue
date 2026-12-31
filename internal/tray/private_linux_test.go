package tray

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/worker"
)

// Only the child reaches D-Bus. The parent supplies a fresh session address
// even when a developer runs the test from a desktop.
func TestPrivateSession(t *testing.T) {
	if os.Getenv("SQ_TEST_PRIVATE_BUS") != "child" {
		bin, err := exec.LookPath("dbus-run-session")
		if err != nil {
			t.Skip("no dbus-run-session")
		}
		d := t.TempDir()
		cmd := exec.CommandContext(t.Context(), bin, "--", os.Args[0], "-test.run=^TestPrivateSession$")
		cmd.Env = []string{"SQ_TEST_PRIVATE_BUS=child", "PATH=" + os.Getenv("PATH"), "HOME=" + d, "XDG_RUNTIME_DIR=" + d, "XDG_CONFIG_HOME=" + d, "XDG_DATA_HOME=" + d, "XDG_CACHE_HOME=" + d, "XDG_STATE_HOME=" + d, "TMPDIR=" + os.TempDir(), "GORACE=atexit_sleep_ms=0"}
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %v", b, err)
		}
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	path, err := address(os.Getenv("DBUS_SESSION_BUS_ADDRESS"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	host := bus{Conn: conn, in: bufio.NewReader(conn), service: watcher}
	missing := make(chan bool, 1)
	clicks := make(chan Item, 1)
	source := Source{Read: func(context.Context, bool) View {
		return View{Local: &worker.Status{Phase: "available", Model: "local"}}
	},
		Missing: func(context.Context) { missing <- true },
		Do:      func(_ context.Context, i Item) bool { clicks <- i; return false }}
	done := make(chan error, 1)
	go func() { done <- Run(ctx, source) }()
	select {
	case <-missing:
	case err := <-done:
		t.Fatal("tray exited before the host started", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if ok, err := host.start(); err != nil || !ok {
		t.Fatal(err)
	}
	var dest string
	for dest == "" {
		m, err := readMessage(host.in)
		if err != nil {
			t.Fatal(err)
		}
		if m.member == "RegisterStatusNotifierItem" {
			dest = m.read().str()
			if err := host.send(message{kind: 2, to: m.from, reply: m.serial}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if dest != name+"-"+strconv.Itoa(os.Getpid())+"-1" {
		t.Fatal(dest)
	}
	if err := Run(ctx, source); err != nil {
		t.Fatal("second instance", err)
	}
	get := message{kind: 1, path: menuPath, iface: menuIface, member: "GetLayout", to: dest, sig: "iias"}
	get.body.u(0)
	get.body.u(^uint32(0))
	get.body.u(0)
	var id uint32
	for id == 0 {
		reply, err := host.call(get)
		if err != nil {
			t.Fatal(err)
		}
		r := reply.read()
		r.u()
		r.align(8)
		r.u()
		size := int(r.u())
		r.align(8)
		r.take(size)
		r.u()
		for !r.end() && !r.bad {
			if r.sig() != nodeSig {
				t.Fatal("layout signature")
			}
			r.align(8)
			candidate := r.u()
			size = int(r.u())
			r.align(8)
			props := r.take(size)
			size = int(r.u())
			r.take(size)
			if strings.Contains(string(props), "Pause") {
				id = candidate
				break
			}
		}
		if r.bad {
			t.Fatal("layout encoding")
		}
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		if id == 0 {
			time.Sleep(20 * time.Millisecond)
		}
	}
	ev := message{kind: 1, path: menuPath, iface: menuIface, member: "Event", to: dest, sig: "isvu"}
	ev.body.u(id)
	ev.body.str("clicked")
	ev.body.sig("i")
	ev.body.u(0)
	ev.body.u(0)
	if _, err := host.call(ev); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-clicks:
		if got.Action != "pause" {
			t.Fatal(got)
		}
	case err := <-done:
		t.Fatal("tray exited", err)
	case <-ctx.Done():
		t.Fatal(fmt.Sprint(ctx.Err()))
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
