package tray

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	daemon       = "org.freedesktop.DBus"
	busPath      = "/org/freedesktop/DBus"
	instanceName = "ai.sparequeue.Tray"
	name         = "org.kde.StatusNotifierItem"
	watcher      = "org.kde.StatusNotifierWatcher"
	watcherPath  = "/StatusNotifierWatcher"
	itemPath     = "/StatusNotifierItem"
	menuPath     = "/Menu"
	menuIface    = "com.canonical.dbusmenu"
	propsIface   = "org.freedesktop.DBus.Properties"
)

type Source struct {
	Read    func(context.Context, bool) View
	Do      func(context.Context, Item) bool
	Missing func(context.Context)
}

func address(addr string) (string, error) {
	if addr == "" {
		if dir := os.Getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(dir) {
			return filepath.Join(dir, "bus"), nil
		}
	}
	for _, entry := range strings.Split(addr, ";") {
		rest, ok := strings.CutPrefix(entry, "unix:")
		if !ok {
			continue
		}
		for _, field := range strings.Split(rest, ",") {
			k, v, _ := strings.Cut(field, "=")
			path, err := url.PathUnescape(v)
			if err != nil || len(path) == 0 || strings.ContainsRune(path, 0) {
				continue
			}
			if k == "path" && filepath.IsAbs(path) {
				return path, nil
			}
			if k == "abstract" {
				return "@" + path, nil
			}
		}
	}
	return "", errors.New("no local desktop session bus")
}

type bus struct {
	net.Conn
	in       *bufio.Reader
	serial   uint32
	instance string
	service  string
}

func (b *bus) send(m message) error {
	if len(m.body) > maxBody {
		return malformed
	}
	b.serial++
	if b.serial == 0 {
		b.serial++
	}
	b.SetWriteDeadline(time.Now().Add(3 * time.Second))
	_, err := b.Write(m.frame(b.serial))
	return err
}
func method(member, sig string) message {
	return message{kind: 1, path: busPath, to: daemon, iface: daemon, member: member, sig: sig}
}

func (b *bus) call(m message) (message, error) {
	if err := b.send(m); err != nil {
		return message{}, err
	}
	for {
		got, err := readMessage(b.in)
		if err != nil {
			return message{}, err
		}
		if got.reply == b.serial && got.kind == 2 {
			return got, nil
		}
		if got.reply == b.serial && got.kind == 3 {
			return got, errors.New("session bus refused " + m.member)
		}
	}
}

func (b *bus) start() (bool, error) {
	b.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := fmt.Fprintf(b, "\x00AUTH EXTERNAL %x\r\n", strconv.Itoa(os.Getuid())); err != nil {
		return false, err
	}
	line, err := b.in.ReadSlice('\n')
	if err != nil || !strings.HasPrefix(string(line), "OK ") {
		return false, errors.New("session bus authentication failed")
	}
	if _, err := io.WriteString(b, "BEGIN\r\n"); err != nil {
		return false, err
	}
	if _, err := b.call(method("Hello", "")); err != nil {
		return false, err
	}
	if b.instance != "" {
		ok, err := b.requestName(b.instance)
		if err != nil || !ok {
			return false, err
		}
	}
	ok, err := b.requestName(b.service)
	if err != nil || !ok {
		return false, err
	}
	return true, nil
}

func (b *bus) requestName(busName string) (bool, error) {
	req := method("RequestName", "su")
	req.body.str(busName)
	req.body.u(4)
	reply, err := b.call(req)
	if err != nil {
		return false, err
	}
	if reply.sig != "u" {
		return false, malformed
	}
	return reply.read().u() == 1, nil
}

func (b *bus) subscribe() (bool, error) {
	match := method("AddMatch", "s")
	match.body.str("type='signal',sender='" + daemon + "',interface='" + daemon + "',member='NameOwnerChanged',arg0='" + watcher + "'")
	if _, err := b.call(match); err != nil {
		return false, err
	}
	q := method("NameHasOwner", "s")
	q.body.str(watcher)
	reply, err := b.call(q)
	if err != nil {
		return false, err
	}
	b.SetDeadline(time.Time{})
	return reply.read().u() == 1, nil
}
func (b *bus) register() (uint32, error) {
	m := message{kind: 1, to: watcher, path: watcherPath, iface: watcher, member: "RegisterStatusNotifierItem", sig: "s"}
	m.body.str(b.service)
	if err := b.send(m); err != nil {
		return 0, err
	}
	return b.serial, nil
}

func (b *bus) changes(l *layout) error {
	m := message{kind: 4, path: menuPath, iface: menuIface, member: "LayoutUpdated", sig: "ui"}
	m.body.u(l.revision)
	m.body.u(0)
	if err := b.send(m); err != nil {
		return err
	}
	return b.send(message{kind: 4, path: itemPath, iface: name, member: "NewIcon"})
}

func serve(parent context.Context, conn net.Conn, s Source) error {
	// LIFO defer order: conn.Close() unblocks reader, cancel() ends poll/dialogs, wg.Wait() joins both.
	var wg sync.WaitGroup
	defer wg.Wait()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	b := bus{Conn: conn, in: bufio.NewReaderSize(conn, 4096), instance: instanceName, service: name + "-" + strconv.Itoa(os.Getpid()) + "-1"}
	ok, err := b.start()
	if err != nil || !ok {
		return err
	}
	present, err := b.subscribe()
	if err != nil {
		return err
	}
	actions := make(chan Item, 128)
	views := make(chan View, 1)
	watching := make(chan bool, 1)
	setWatching := func(v bool) {
		select {
		case <-watching:
		default:
		}
		watching <- v
	}
	setWatching(false)
	wg.Go(func() { s.poll(ctx, cancel, views, actions, watching) })
	msgs := make(chan message)
	lost := make(chan error, 1)
	wg.Go(func() { readBusMessages(ctx, b.in, msgs, lost) })
	return b.serveLoop(ctx, s, present, views, actions, msgs, lost, setWatching)
}

func (s Source) poll(ctx context.Context, cancel context.CancelFunc, views chan<- View, actions <-chan Item, watching <-chan bool) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var visible bool
	for {
		select {
		case <-ctx.Done():
			return
		case visible = <-watching:
		case <-tick.C:
		case item := <-actions:
			if s.Do != nil && s.Do(ctx, item) {
				cancel()
				return
			}
		}
		if s.Read != nil {
			view := s.Read(ctx, visible)
			select {
			case views <- view:
			case <-ctx.Done():
				return
			}
		}
	}
}
