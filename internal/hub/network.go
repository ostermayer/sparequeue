package hub

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/transport"
)

type Network struct {
	Address         string
	Active, Blocked bool
}

func Networks(ctx context.Context, p config.Paths) ([]Network, error) {
	var n []Network
	err := transport.Ask(ctx, ControlSocket(p), "GET", "/network", &n)
	return n, err
}
func (rt *poolRuntime) network() []Network {
	rt.reloadMu.Lock()
	defer rt.reloadMu.Unlock()
	var ns []Network
	for address, l := range rt.listeners {
		ns = append(ns, Network{address, l.active.Load(), l.blocked.Load()})
	}
	return ns
}

type poolListener struct {
	address         string
	active, blocked atomic.Bool
	cancel          context.CancelFunc
	done, ready     chan struct{}
}

func (l *poolListener) stop() {
	l.cancel()
	<-l.done
}

// A bound socket can survive removal of its interface. Rebind when it comes
// back, without interrupting a second listener or local work.
func (l *poolListener) run(ctx context.Context, s *pool.Server, present func(string) bool, interval time.Duration) {
	ticks := time.NewTicker(interval)
	defer ticks.Stop()
	ready := l.ready
	var closeServer context.CancelFunc
	var served chan struct{}
	for {
		if served == nil {
			l.blocked.Store(false)
			if present(l.address) {
				listener, err := net.Listen("tcp", l.address)
				if err == nil {
					serveCtx, cancel := context.WithCancel(ctx)
					closeServer = cancel
					served = make(chan struct{})
					l.active.Store(true)
					go func(done chan struct{}) {
						defer close(done)
						defer listener.Close()
						_ = s.Serve(serveCtx, listener)
					}(served)
				} else if !errors.Is(err, syscall.EADDRNOTAVAIL) {
					l.blocked.Store(true)
				}
			}
		}
		if ready != nil {
			close(ready)
			ready = nil
		}
		select {
		case <-ctx.Done():
		case <-served:
		case <-ticks.C:
			if served == nil || present(l.address) {
				continue
			}
		}
		if served != nil {
			closeServer()
			<-served
			served = nil
			l.active.Store(false)
		}
		if ctx.Err() != nil {
			return
		}
		// A permanent listener or key error must not cause a busy loop.
		select {
		case <-ctx.Done():
			return
		case <-ticks.C:
		}
	}
}
func addressPresent(address string) bool {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	a, err := netip.ParseAddr(host)
	if err != nil || a.IsLoopback() || a.IsUnspecified() {
		return true
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return true
	}
	return slices.ContainsFunc(addrs, func(v net.Addr) bool {
		ip, _, _ := net.ParseCIDR(v.String())
		return ip.Equal(a.AsSlice())
	})
}
