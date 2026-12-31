package pool

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"strings"
)

const (
	joinCodeTag   = "sparequeue-join-code-1"
	joinNonceSize = 32
)

func rawKeyFingerprint(pub ed25519.PublicKey) ([sha256.Size]byte, error) {
	if len(pub) != ed25519.PublicKeySize {
		return [sha256.Size]byte{}, errors.New("invalid Ed25519 public key")
	}
	spki, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(spki), nil
}

func writeLenPrefixed(h interface{ Write([]byte) (int, error) }, data []byte) {
	var sz [4]byte
	binary.BigEndian.PutUint32(sz[:], uint32(len(data)))
	_, _ = h.Write(sz[:])
	_, _ = h.Write(data)
}

// JoinCode computes the unbiased 6-digit matching code from the raw 32-byte key fingerprints
// presented on the TLS connection and both 32-byte nonces.
func JoinCode(hubPub, workerPub ed25519.PublicKey, nonceW, nonceH []byte) (string, error) {
	if len(nonceW) != joinNonceSize || len(nonceH) != joinNonceSize {
		return "", errors.New("invalid join nonce size")
	}
	hubFP, err := rawKeyFingerprint(hubPub)
	if err != nil {
		return "", err
	}
	workerFP, err := rawKeyFingerprint(workerPub)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	writeLenPrefixed(h, []byte(joinCodeTag))
	writeLenPrefixed(h, hubFP[:])
	writeLenPrefixed(h, workerFP[:])
	writeLenPrefixed(h, nonceW)
	writeLenPrefixed(h, nonceH)
	digest := h.Sum(nil)

	const mod = 1_000_000
	const limit = (math.MaxUint32 / mod) * mod
	for counter := uint32(0); ; counter++ {
		for off := 0; off+4 <= len(digest); off += 4 {
			v := binary.BigEndian.Uint32(digest[off : off+4])
			if v < limit {
				return fmt.Sprintf("%06d", v%mod), nil
			}
		}
		nh := sha256.New()
		_, _ = nh.Write(digest)
		var cbuf [4]byte
		binary.BigEndian.PutUint32(cbuf[:], counter)
		_, _ = nh.Write(cbuf[:])
		digest = nh.Sum(nil)
	}
}

// FormatJoinCode formats 6 digits as "482 913".
func FormatJoinCode(code string) string {
	if len(code) == 6 {
		return code[:3] + " " + code[3:]
	}
	return code
}

// NormalizeJoinCode accepts 6 ASCII digits with optional spaces/hyphens and returns "482913".
func NormalizeJoinCode(raw string) (string, bool) {
	var b strings.Builder
	for _, r := range raw {
		if r == ' ' || r == '-' || r == '\t' {
			continue
		}
		if r < '0' || r > '9' {
			return "", false
		}
		b.WriteRune(r)
	}
	s := b.String()
	return s, len(s) == 6
}

// InviteNeedsPublicConfirm reports whether any invite address is a public IP or a host name.
func InviteNeedsPublicConfirm(inv Invite) (bool, []string) {
	var nonPrivate []string
	for _, address := range append([]string{inv.Address}, inv.Alternates...) {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			nonPrivate = append(nonPrivate, address)
			continue
		}
		addr, err := netip.ParseAddr(host)
		if err != nil || !IsPrivateAddr(addr.Unmap()) {
			nonPrivate = append(nonPrivate, address)
		}
	}
	return len(nonPrivate) > 0, nonPrivate
}

func matchCodeHash(code, expectedHash string) bool {
	norm, ok := NormalizeJoinCode(code)
	if !ok {
		return false
	}
	return MatchSecretHash(norm, expectedHash)
}

// VerifyCommit compares SHA-256(nonceW) with hexCommit in constant time.
func VerifyCommit(nonceW []byte, hexCommit string) bool {
	if len(nonceW) != joinNonceSize || !ValidFingerprint(hexCommit) {
		return false
	}
	sum := sha256.Sum256(nonceW)
	want := make([]byte, sha256.Size)
	for i := range sha256.Size {
		hi := fromHexNibble(hexCommit[i*2])
		lo := fromHexNibble(hexCommit[i*2+1])
		want[i] = hi<<4 | lo
	}
	return subtle.ConstantTimeCompare(sum[:], want) == 1
}

func fromHexNibble(c byte) byte {
	if c >= '0' && c <= '9' {
		return c - '0'
	}
	return c - 'a' + 10
}
