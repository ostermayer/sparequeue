package pool

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
)

func readLineLimited(r io.Reader, limit int) ([]byte, error) {
	br := bufio.NewReaderSize(io.LimitReader(r, int64(limit)+1), limit+1)
	line, err := br.ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	line = bytes.TrimSpace(line)
	if len(line) == 0 || len(line) > limit {
		return nil, errors.New("invalid line")
	}
	return line, nil
}

func decodeStrictJSON(data []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data")
	}
	return nil
}

func writeJSONLine(w io.Writer, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = w.Write(append(data, '\n'))
	return err
}

func remoteHost(addr net.Addr) string {
	if addr == nil {
		return ""
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		return addr.String()
	}
	return host
}

// handleJoin implements the 4-message commit/reveal join protocol.
func (s *Server) handleJoin(conn *tls.Conn, remoteIP string, hubKey *Key, tlsWorkerPub ed25519.PublicKey, firstDeadline time.Time, release func()) {
	defer conn.Close()
	if len(tlsWorkerPub) != ed25519.PublicKeySize {
		return
	}
	stepLimit := s.joinLimit()

	// Step 1: at most 5s total from accept until the first complete line; free pre-auth slot right after.
	step1End := time.Now().Add(stepLimit)
	if firstDeadline.Before(step1End) {
		step1End = firstDeadline
	}
	_ = conn.SetDeadline(step1End)
	line, err := readLineLimited(conn, maxJoinBytes)
	release()
	if err != nil {
		s.limits.recordFailure(remoteIP, s.now())
		_ = writeJSONLine(conn, joinNonceMsg{Error: ErrInviteRefused.Error()})
		return
	}
	var req joinRequest
	if err := decodeStrictJSON(line, &req); err != nil {
		s.limits.recordFailure(remoteIP, s.now())
		_ = writeJSONLine(conn, joinNonceMsg{Error: ErrInviteRefused.Error()})
		return
	}
	pubBytes, err := base64.StdEncoding.DecodeString(req.PublicKey)
	if err != nil || !bytes.Equal(pubBytes, tlsWorkerPub) || !ValidFingerprint(req.Commit) || (req.Name != "" && !config.ValidName(req.Name)) {
		s.limits.recordFailure(remoteIP, s.now())
		_ = writeJSONLine(conn, joinNonceMsg{Error: ErrInviteRefused.Error()})
		return
	}
	pub := tlsWorkerPub

	// Check and burn the secret before storing anything or generating nonces.
	inv, firstAlert, err := s.Store.burnInvite(req.Secret, req.Name, remoteIP, s.now())
	if err != nil {
		s.limits.recordFailure(remoteIP, s.now())
		if errors.Is(err, ErrInviteUsed) {
			if firstAlert && s.OnUsedInvite != nil {
				s.OnUsedInvite(UsedInviteAlert{InviteID: inv.ID, Name: inv.UsedBy, Address: inv.UsedFrom})
			}
			_ = writeJSONLine(conn, joinNonceMsg{Error: "used"})
			return
		}
		_ = writeJSONLine(conn, joinNonceMsg{Error: ErrInviteRefused.Error()})
		return
	}

	// Step 2: send fresh 32-byte hub nonce.
	nonceH := make([]byte, joinNonceSize)
	if _, err := rand.Read(nonceH); err != nil {
		return
	}
	_ = conn.SetDeadline(time.Now().Add(stepLimit))
	if err := writeJSONLine(conn, joinNonceMsg{Nonce: base64.StdEncoding.EncodeToString(nonceH)}); err != nil {
		return
	}

	// Step 3: read worker's revealed 32-byte nonceW and verify commit == SHA-256(nonceW).
	_ = conn.SetDeadline(time.Now().Add(stepLimit))
	revLine, err := readLineLimited(conn, maxJoinBytes)
	if err != nil {
		return // invite stays burned, no pending entry created
	}
	var rev joinNonceMsg
	if err := decodeStrictJSON(revLine, &rev); err != nil || rev.Error != "" {
		return
	}
	nonceW, err := base64.StdEncoding.DecodeString(rev.Nonce)
	if err != nil || !VerifyCommit(nonceW, req.Commit) {
		return
	}

	// Step 4: compute 6-digit matching code from real TLS hub key and worker key, store pending.
	code, err := JoinCode(hubKey.Public, pub, nonceW, nonceH)
	if err != nil {
		return
	}
	var reserved []string
	if s.Reserved != nil {
		reserved = s.Reserved()
	}
	pending, err := s.Store.AddPending(inv, req.Name, remoteIP, pub, code, reserved, s.now())
	if err != nil {
		_ = writeJSONLine(conn, joinResponse{Error: ErrInviteRefused.Error()})
		return
	}
	if s.OnPending != nil {
		s.OnPending(pending.summary())
	}
	_ = conn.SetDeadline(time.Now().Add(stepLimit))
	_ = writeJSONLine(conn, joinResponse{Status: "pending", Name: pending.Name})
}

// handleRefresh verifies and burns an invite for an enrolled worker refreshing its address.
// Keeps the pre-auth slot until return and counts any failure against the per-IP limiter.
func (s *Server) handleRefresh(conn *tls.Conn, remoteIP, workerName, fp string, firstDeadline time.Time) {
	defer conn.Close()
	if fp == "" || workerName == "" {
		s.limits.recordFailure(remoteIP, s.now())
		return
	}
	stepEnd := time.Now().Add(s.joinLimit())
	if firstDeadline.Before(stepEnd) {
		stepEnd = firstDeadline
	}
	_ = conn.SetDeadline(stepEnd)
	line, err := readLineLimited(conn, maxJoinBytes)
	if err != nil {
		s.limits.recordFailure(remoteIP, s.now())
		return
	}
	var req refreshRequest
	if err := decodeStrictJSON(line, &req); err != nil || req.Secret == "" {
		s.limits.recordFailure(remoteIP, s.now())
		return
	}
	inv, firstAlert, err := s.Store.burnRefreshConnected(req.Secret, fp, workerName, conn.LocalAddr().String(), remoteIP, s.now())
	if err != nil {
		s.limits.recordFailure(remoteIP, s.now())
		if errors.Is(err, ErrInviteUsed) && firstAlert && s.OnUsedInvite != nil {
			s.OnUsedInvite(UsedInviteAlert{InviteID: inv.ID, Name: inv.UsedBy, Address: inv.UsedFrom})
		}
		return
	}
	_, _ = conn.Write([]byte{1})
}

func (s *Server) handlePendingPoll(conn *tls.Conn, fp string) {
	defer conn.Close()
	if fp == "" {
		return
	}
	_ = conn.SetDeadline(time.Now().Add(s.joinLimit()))
	st, name, err := s.Store.PendingStatus(fp, s.now())
	if err != nil || st == "unknown" {
		return
	}
	_ = writeJSONLine(conn, joinResponse{Status: st, Name: name})
}

func (s *Server) clientConfig(hello *tls.ClientHelloInfo, remoteIP string, key *Key, authedWorker, authedFP *string, joinWorkerPub *ed25519.PublicKey, joinAllowed *bool) (*tls.Config, error) {
	// Client must offer exactly one known ALPN.
	if len(hello.SupportedProtos) != 1 {
		return nil, errors.New("refused")
	}
	proto := hello.SupportedProtos[0]
	switch proto {
	case ALPNJoin:
		if !s.limits.allowed(remoteIP, s.now()) {
			return nil, errors.New("refused")
		}
		active, err := s.Store.HasActiveInvites(s.now())
		if err != nil || !active {
			return nil, errors.New("refused")
		}
		*joinAllowed = true
		return &tls.Config{
			MinVersion:             tls.VersionTLS13,
			MaxVersion:             tls.VersionTLS13,
			SessionTicketsDisabled: true,
			Certificates:           []tls.Certificate{key.Cert},
			NextProtos:             []string{ALPNJoin},
			ClientAuth:             tls.RequireAnyClientCert,
			VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
				pub, fp, err := PeerFingerprint(rawCerts)
				if err != nil {
					return errors.New("refused")
				}
				*joinWorkerPub = pub
				*authedFP = fp
				return nil
			},
		}, nil
	case ALPNPending:
		// ALPNPending never counts in or blocks on the per-IP failure limiter (pre-auth slots cap concurrency).
		return &tls.Config{
			MinVersion:             tls.VersionTLS13,
			MaxVersion:             tls.VersionTLS13,
			SessionTicketsDisabled: true,
			Certificates:           []tls.Certificate{key.Cert},
			NextProtos:             []string{ALPNPending},
			ClientAuth:             tls.RequireAnyClientCert,
			VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
				_, fp, err := PeerFingerprint(rawCerts)
				if err != nil {
					return errors.New("refused")
				}
				st, _, err := s.Store.PendingStatusReadOnly(fp, s.now())
				if err != nil || st == "unknown" {
					return errors.New("refused")
				}
				*authedFP = fp
				return nil
			},
		}, nil
	case ALPNWorker, alpnRefresh:
		if proto == alpnRefresh {
			if !s.limits.allowed(remoteIP, s.now()) {
				return nil, errors.New("refused")
			}
			*joinAllowed = true
		}
		return &tls.Config{
			MinVersion:             tls.VersionTLS13,
			MaxVersion:             tls.VersionTLS13,
			SessionTicketsDisabled: true,
			Certificates:           []tls.Certificate{key.Cert},
			NextProtos:             []string{proto},
			ClientAuth:             tls.RequireAnyClientCert,
			VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
				_, fp, err := PeerFingerprint(rawCerts)
				if err != nil {
					return errors.New("refused")
				}
				w, ok, err := s.Store.LookupWorker(fp)
				if err != nil || !ok {
					return errors.New("refused")
				}
				*authedWorker = w.Name
				*authedFP = fp
				return nil
			},
		}, nil
	default:
		return nil, errors.New("refused")
	}
}
