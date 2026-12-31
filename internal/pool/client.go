package pool

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/transport"
)

// JoinResult is returned by StartJoin: either an address refresh (Joined != nil)
// or a new join request awaiting hub code approval (Pending != nil).
type JoinResult struct {
	Joined  *Joined      `json:"joined,omitempty"`
	Pending *PendingJoin `json:"pending,omitempty"`
}

// StartJoin redeems a one-time invite via the 4-message commit/reveal handshake.
// It verifies the pinned hub key before sending the secret, computes the 6-digit matching code from
// the TLS-presented raw keys, and saves pending state in pending.json until approved.
func StartJoin(ctx context.Context, stateDir, inviteToken, desiredName string) (JoinResult, error) {
	inv, err := ParseInvite(inviteToken)
	if err != nil {
		return JoinResult{}, err
	}
	store, err := Open(stateDir)
	if err != nil {
		return JoinResult{}, err
	}
	if current, e := store.LoadJoined(); e == nil {
		if !EqualFingerprint(current.HubFingerprint, inv.Fingerprint) {
			return JoinResult{}, errors.New("the hub key differs, check it before using sq leave")
		}
		j, err := store.refresh(ctx, current, inv)
		if err != nil {
			return JoinResult{}, err
		}
		return JoinResult{Joined: &j}, nil
	} else if !errors.Is(e, ErrNotJoined) {
		return JoinResult{}, e
	}
	name := desiredName
	if name == "" {
		name = DefaultWorkerName()
	}
	if !config.ValidName(name) {
		return JoinResult{}, fmt.Errorf("%q is not a valid worker name", name)
	}
	key, err := generateKey("sparequeue-worker", false)
	if err != nil {
		return JoinResult{}, err
	}
	nonceW := make([]byte, joinNonceSize)
	if _, err := rand.Read(nonceW); err != nil {
		return JoinResult{}, err
	}
	commitSum := sha256.Sum256(nonceW)
	commitHex := hex.EncodeToString(commitSum[:])

	var hubPub ed25519.PublicKey
	cfg := pinnedHubConfig(inv.Fingerprint, ALPNJoin, &key.Cert)
	origVerify := cfg.VerifyPeerCertificate
	cfg.VerifyPeerCertificate = func(rawCerts [][]byte, verified [][]*x509.Certificate) error {
		if err := origVerify(rawCerts, verified); err != nil {
			return err
		}
		pub, _, err := PeerFingerprint(rawCerts)
		if err != nil {
			return err
		}
		hubPub = pub
		return nil
	}
	conn, route, err := dialRoutes(ctx, inv.Address, inv.Alternates, cfg)
	if err != nil {
		return JoinResult{}, err
	}
	defer conn.Close()

	// Step 1: send secret, name, public key, and commit = SHA-256(nonceW).
	_ = conn.SetDeadline(time.Now().Add(defaultJoinTimeout))
	reqBytes, err := json.Marshal(joinRequest{
		Secret:    inv.Secret,
		Name:      name,
		PublicKey: base64.StdEncoding.EncodeToString(key.Public),
		Commit:    commitHex,
	})
	if err != nil {
		return JoinResult{}, err
	}
	if _, err := conn.Write(append(reqBytes, '\n')); err != nil {
		return JoinResult{}, fmt.Errorf("send invite: %w", err)
	}

	// Step 2: read hub's 32-byte nonceH (or refused / used error).
	_ = conn.SetDeadline(time.Now().Add(defaultJoinTimeout))
	nonceLine, err := readLineLimited(conn, maxJoinBytes)
	if err != nil {
		return JoinResult{}, errors.New("The connection broke. Ask for a new invite.")
	}
	var hubNonce joinNonceMsg
	if err := decodeStrictJSON(nonceLine, &hubNonce); err != nil {
		return JoinResult{}, ErrInviteRefused
	}
	if hubNonce.Error == "used" {
		return JoinResult{}, ErrInviteUsed
	}
	if hubNonce.Error != "" {
		return JoinResult{}, ErrInviteRefused
	}
	nonceH, err := base64.StdEncoding.DecodeString(hubNonce.Nonce)
	if err != nil || len(nonceH) != joinNonceSize {
		return JoinResult{}, errors.New("The connection broke. Ask for a new invite.")
	}

	// Step 3: reveal nonceW to the hub.
	_ = conn.SetDeadline(time.Now().Add(defaultJoinTimeout))
	if err := writeJSONLine(conn, joinNonceMsg{Nonce: base64.StdEncoding.EncodeToString(nonceW)}); err != nil {
		return JoinResult{}, errors.New("The connection broke. Ask for a new invite.")
	}

	// Step 4: read pending acknowledgement with assigned display name.
	_ = conn.SetDeadline(time.Now().Add(defaultJoinTimeout))
	replyLine, err := readLineLimited(conn, maxJoinBytes)
	if err != nil {
		return JoinResult{}, errors.New("The connection broke. Ask for a new invite.")
	}
	var resp joinResponse
	if err := decodeStrictJSON(replyLine, &resp); err != nil || resp.Error != "" || resp.Status != "pending" || !config.ValidName(resp.Name) {
		return JoinResult{}, ErrInviteRefused
	}

	// Compute matching code from actual TLS-presented hub key and worker key.
	code, err := JoinCode(hubPub, key.Public, nonceW, nonceH)
	if err != nil {
		return JoinResult{}, err
	}
	pending := PendingJoin{
		HubAddress:     route[0],
		Alternates:     route[1:],
		HubFingerprint: inv.Fingerprint,
		WorkerName:     resp.Name,
		Code:           code,
		Created:        time.Now().UTC().Truncate(time.Second),
	}
	if err := store.SavePendingJoin(key, pending); err != nil {
		return JoinResult{}, err
	}
	return JoinResult{Pending: &pending}, nil
}

// OfferOverTLS connects a joined worker to its pinned hub with mutual TLS 1.3 and serves handler
// using the exact same HTTP/2 tunnel protocol as SSH.
func OfferOverTLS(ctx context.Context, stateDir string, handler http.Handler) error {
	store, err := Open(stateDir)
	if err != nil {
		return err
	}
	joined, key, err := store.loadWorkerIdentity()
	if err != nil {
		return err
	}
	conn, route, err := dialRoutes(ctx, joined.HubAddress, joined.Alternates, pinnedHubConfig(joined.HubFingerprint, ALPNWorker, &key.Cert))
	if err != nil {
		return err
	}
	defer conn.Close()
	if route[0] != joined.HubAddress {
		next := joined
		next.HubAddress, next.Alternates = route[0], route[1:]
		if err := store.saveRoute(joined, next); err != nil {
			return err
		}
	}
	return transport.Offer(ctx, streamConn{conn}, handler)
}

func pinnedHubConfig(expectedFingerprint, alpn string, clientCert *tls.Certificate) *tls.Config {
	cfg := &tls.Config{
		MinVersion:         tls.VersionTLS13,
		MaxVersion:         tls.VersionTLS13,
		NextProtos:         []string{alpn},
		InsecureSkipVerify: true, // Verified below by pinned Ed25519 public key fingerprint before any data is sent.
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			_, fp, err := PeerFingerprint(rawCerts)
			if err != nil {
				return errors.New("hub key is invalid")
			}
			if !EqualFingerprint(fp, expectedFingerprint) {
				return errors.New("hub key fingerprint does not match the invite")
			}
			return nil
		},
	}
	if clientCert != nil {
		cfg.Certificates = []tls.Certificate{*clientCert}
	}
	return cfg
}

// DefaultWorkerName derives a valid worker name from the host name, falling back to "worker-1".
func DefaultWorkerName() string {
	host, err := os.Hostname()
	if err != nil {
		return "worker-1"
	}
	host, _, _ = strings.Cut(strings.ToLower(host), ".")
	var b strings.Builder
	for i := range len(host) {
		c := host[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('-')
		}
	}
	name := strings.Trim(b.String(), "-")
	if len(name) > 63 {
		name = strings.TrimRight(name[:63], "-")
	}
	if !config.ValidName(name) {
		return "worker-1"
	}
	return name
}

func (s *Store) refresh(ctx context.Context, old Joined, inv Invite) (Joined, error) {
	_, key, err := s.loadWorkerIdentity()
	if err != nil {
		return Joined{}, err
	}
	conn, route, err := dialRoutes(ctx, inv.Address, inv.Alternates, pinnedHubConfig(old.HubFingerprint, alpnRefresh, &key.Cert))
	if err != nil {
		return Joined{}, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(defaultHandshakeTimeout))
	if err := writeJSONLine(conn, refreshRequest{Secret: inv.Secret}); err != nil {
		return Joined{}, errors.New("the hub did not recognize this worker, check sq workers on the hub")
	}
	var ack [1]byte
	if _, err = io.ReadFull(conn, ack[:]); err != nil || ack[0] != 1 {
		return Joined{}, errors.New("the hub did not recognize this worker, check sq workers on the hub")
	}
	next := old
	next.HubAddress, next.Alternates = route[0], route[1:]
	return next, s.saveRoute(old, next)
}

func dialRoutes(ctx context.Context, first string, others []string, cfg *tls.Config) (net.Conn, []string, error) {
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: defaultHandshakeTimeout}, Config: cfg}
	route := append([]string{first}, others...)
	var failure error
	for i, a := range route {
		conn, err := d.DialContext(ctx, "tcp", a)
		if err == nil {
			copy(route[1:i+1], route[:i])
			route[0] = a
			return conn, route, nil
		}
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		var ne net.Error
		if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) || errors.As(err, &ne) && ne.Timeout() {
			if failure == nil {
				_, port, _ := net.SplitHostPort(a)
				failure = fmt.Errorf("The hub did not answer at %s. Check that both computers are on the same network and that the hub's firewall allows port %s.", a, port)
			}
		} else {
			failure = err
		}
	}
	return nil, nil, failure
}
