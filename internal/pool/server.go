package pool

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/ostermayer/sparequeue/internal/transport"
)

const (
	alpnRefresh = "sparequeue-refresh-1"
	ALPNJoin    = "sparequeue-join-2"
	ALPNPending = "sparequeue-pending-1"
	ALPNWorker  = "sparequeue-worker-1"

	defaultHandshakeTimeout = 5 * time.Second
	defaultJoinTimeout      = 5 * time.Second
	maxJoinBytes            = 4 << 10
	maxConcurrentPreAuth    = 64
	maxPerIPFailures        = 5
	rateWindow              = 10 * time.Minute
)

type refreshRequest struct {
	Secret string `json:"secret"`
}

type joinRequest struct {
	Secret    string `json:"secret"`
	Name      string `json:"name,omitempty"`
	PublicKey string `json:"public_key"`
	Commit    string `json:"commit"`
}

type joinNonceMsg struct {
	Nonce string `json:"nonce,omitempty"`
	Error string `json:"error,omitempty"`
}

type joinResponse struct {
	Status string `json:"status,omitempty"`
	Name   string `json:"name,omitempty"`
	Error  string `json:"error,omitempty"`
}

// streamConn hides *tls.Conn from net/http so transport runs the same HTTP/2 framing as over SSH.
type streamConn struct{ net.Conn }

type activeConn struct {
	cancel context.CancelFunc
}

// Server accepts TLS 1.3 join and mutual-TLS worker connections for a hub.
type Server struct {
	Store            *Store
	Reserved         func() []string
	Socket           func(name string) string
	OnJoin           func(EnrolledWorker)
	OnPending        func(PendingSummary)
	OnUsedInvite     func(UsedInviteAlert)
	Now              func() time.Time
	HandshakeTimeout time.Duration // 0 uses defaultHandshakeTimeout
	JoinTimeout      time.Duration // 0 uses defaultJoinTimeout
	MaxPreAuth       int           // 0 uses maxConcurrentPreAuth

	beforeActivate  func()       // test hook between TLS handshake and worker activation
	onWorkerCleanup func(func()) // test hook around worker active-map cleanup

	mu        sync.Mutex
	active    map[string]*activeConn
	limits    failureLimiter
	initLimit sync.Once
	preAuth   *preAuthLimiter
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Server) handshakeLimit() time.Duration {
	if s.HandshakeTimeout > 0 {
		return s.HandshakeTimeout
	}
	return defaultHandshakeTimeout
}

func (s *Server) joinLimit() time.Duration {
	if s.JoinTimeout > 0 {
		return s.JoinTimeout
	}
	return defaultJoinTimeout
}

func (s *Server) preAuthCap() int {
	if s.MaxPreAuth > 0 {
		return s.MaxPreAuth
	}
	return maxConcurrentPreAuth
}

// Serve accepts connections on listener until ctx ends.
func (s *Server) Serve(ctx context.Context, listener net.Listener) error {
	key, err := s.Store.HubKey()
	if err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()

	s.initLimit.Do(func() { s.preAuth = newPreAuthLimiter(s.preAuthCap(), maxPerIPPreAuth) })
	preAuth := s.preAuth
	var wg sync.WaitGroup
	defer wg.Wait()

	for {
		raw, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		remoteIP := remoteHost(raw.RemoteAddr())
		if !preAuth.acquire(remoteIP) {
			_ = raw.Close()
			continue
		}
		wg.Go(func() { s.handle(ctx, raw, remoteIP, key, preAuth) })
	}
}

// Disconnect closes any active TLS connection for worker name immediately.
func (s *Server) Disconnect(name string) {
	s.mu.Lock()
	entry := s.active[name]
	delete(s.active, name)
	s.mu.Unlock()
	if entry != nil {
		entry.cancel()
	}
}

func (s *Server) handle(ctx context.Context, raw net.Conn, remoteIP string, key *Key, preAuth *preAuthLimiter) {
	released := false
	release := func() {
		if !released {
			released = true
			preAuth.release(remoteIP)
		}
	}
	defer release()

	var authedWorker, authedFP string
	var joinWorkerPub ed25519.PublicKey
	var joinAllowed bool

	cfg := &tls.Config{
		MinVersion:             tls.VersionTLS13,
		MaxVersion:             tls.VersionTLS13,
		SessionTicketsDisabled: true, // never skip VerifyPeerCertificate via TLS resumption
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			return s.clientConfig(hello, remoteIP, key, &authedWorker, &authedFP, &joinWorkerPub, &joinAllowed)
		},
	}

	tlsConn := tls.Server(raw, cfg)
	firstDeadline := time.Now().Add(s.handshakeLimit())
	_ = tlsConn.SetDeadline(firstDeadline)
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		if joinAllowed && ctx.Err() == nil {
			s.limits.recordFailure(remoteIP, s.now())
		}
		_ = tlsConn.Close()
		return
	}

	switch tlsConn.ConnectionState().NegotiatedProtocol {
	case ALPNJoin:
		s.handleJoin(tlsConn, remoteIP, key, joinWorkerPub, firstDeadline, release)
	case ALPNPending:
		// Re-check status under lock, write one status reply, close immediately.
		release()
		s.handlePendingPoll(tlsConn, authedFP)
	case alpnRefresh:
		s.handleRefresh(tlsConn, remoteIP, authedWorker, authedFP, firstDeadline)
	case ALPNWorker:
		if authedWorker == "" || authedFP == "" {
			_ = tlsConn.Close()
			return
		}
		release()
		_ = tlsConn.SetDeadline(time.Time{})
		if s.beforeActivate != nil {
			s.beforeActivate()
		}
		s.handleWorker(ctx, authedWorker, authedFP, tlsConn)
	default:
		_ = tlsConn.Close()
	}
}

func (s *Server) handleWorker(ctx context.Context, name, fp string, conn *tls.Conn) {
	connCtx, cancel := context.WithCancel(ctx)
	entry := &activeConn{cancel: cancel}
	s.mu.Lock()
	w, ok, err := s.Store.LookupWorker(fp)
	if err != nil || !ok || w.Name != name {
		s.mu.Unlock()
		cancel()
		_ = conn.Close()
		return
	}
	if s.active == nil {
		s.active = map[string]*activeConn{}
	}
	if _, exists := s.active[name]; exists {
		s.mu.Unlock()
		cancel()
		_ = conn.Close()
		return
	}
	if w.NeedsAddress {
		_ = s.Store.connected(fp, conn.LocalAddr().String())
	}
	s.active[name] = entry
	s.mu.Unlock()
	defer func() {
		cancel()
		cleanup := func() {
			s.mu.Lock()
			if s.active[name] == entry {
				delete(s.active, name)
			}
			s.mu.Unlock()
		}
		if s.onWorkerCleanup != nil {
			s.onWorkerCleanup(cleanup)
			return
		}
		cleanup()
	}()
	_ = transport.AcceptConn(connCtx, s.Socket(name), streamConn{conn})
}
