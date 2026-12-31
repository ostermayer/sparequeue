package tray

import (
	"bufio"
	"context"
	"net"
	"os"
	"time"
)

func Run(ctx context.Context, s Source) error {
	path, err := address(os.Getenv("DBUS_SESSION_BUS_ADDRESS"))
	if err != nil {
		return err
	}
	dial := func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", path)
	}
	return runWithDial(ctx, dial, s, time.Second, 60*time.Second)
}

func runWithDial(ctx context.Context, dial func(context.Context) (net.Conn, error), s Source, minPause, maxPause time.Duration) error {
	pause := minPause
	connectedOnce := false
	for {
		conn, err := dial(ctx)
		if err == nil {
			started := time.Now()
			connectedOnce = true
			err = serve(ctx, conn, s)
			if err == nil || ctx.Err() != nil {
				return nil
			}
			if time.Since(started) > 5*time.Second {
				pause = minPause
			}
		} else if !connectedOnce {
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
		timer := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		pause = min(pause*2, maxPause)
	}
}

func readBusMessages(ctx context.Context, in *bufio.Reader, msgs chan<- message, lost chan<- error) {
	for {
		m, e := readMessage(in)
		if e != nil {
			lost <- e
			return
		}
		select {
		case msgs <- m:
		case <-ctx.Done():
			return
		}
	}
}

func (b *bus) serveLoop(ctx context.Context, s Source, present bool, views <-chan View, actions chan<- Item, msgs <-chan message, lost <-chan error, setWatching func(bool)) error {
	var l layout
	l.update(View{})
	var regSerial uint32
	var registered bool
	var regTimer *time.Timer
	var regTimeout <-chan time.Time
	stopReg := func() {
		if regTimer != nil {
			regTimer.Stop()
			regTimer = nil
			regTimeout = nil
		}
	}
	defer stopReg()
	startReg := func() error {
		stopReg()
		registered = false
		setWatching(false)
		ser, err := b.register()
		if err != nil {
			return err
		}
		regSerial = ser
		regTimer = time.NewTimer(5 * time.Second)
		regTimeout = regTimer.C
		return nil
	}
	if present {
		if err := startReg(); err != nil {
			return err
		}
	} else if s.Missing != nil {
		go s.Missing(ctx)
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-lost:
			if ctx.Err() != nil {
				return nil
			}
			return err
		case <-regTimeout:
			stopReg()
			regSerial, registered = 0, false
			setWatching(false)
		case view := <-views:
			if l.update(view) && registered {
				if err := b.changes(&l); err != nil {
					return err
				}
			}
		case m := <-msgs:
			if regSerial != 0 && m.reply == regSerial && (m.kind == 2 || m.kind == 3) {
				stopReg()
				regSerial, registered = 0, m.kind == 2
				setWatching(registered)
				if registered {
					if err := b.changes(&l); err != nil {
						return err
					}
				}
				continue
			}
			if m.kind == 4 && m.from == daemon && m.member == "NameOwnerChanged" && m.sig == "sss" {
				r := m.read()
				if r.str() != watcher {
					continue
				}
				r.str()
				if r.str() != "" {
					if err := startReg(); err != nil {
						return err
					}
				} else {
					stopReg()
					regSerial, registered = 0, false
					setWatching(false)
				}
			}
			if m.kind == 1 {
				reply := l.respond(m, actions)
				if m.flags&1 == 0 {
					if err := b.send(reply); err != nil {
						return err
					}
				}
			}
		}
	}
}
