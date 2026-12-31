package pool

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	InvitePrefix   = "sq1."
	InviteLifetime = 10 * time.Minute
	SecretBytes    = 24 // 192 bits (>= 128 bits)
	MinSecretBytes = 16 // 128 bits
	MaxInviteBytes = 512
)

// Invite is the one-time token printed by the hub and pasted into `sq join -`.
type Invite struct {
	Alternates  []string `json:"b,omitempty"`
	Address     string   `json:"a"`
	Fingerprint string   `json:"f"`
	Secret      string   `json:"s"`
}

// EncodeInvite serializes an invite into a single copy-pasteable token.
func EncodeInvite(inv Invite) (string, error) {
	if err := validateInvite(inv); err != nil {
		return "", err
	}
	data, err := json.Marshal(inv)
	if err != nil {
		return "", err
	}
	token := InvitePrefix + base64.RawURLEncoding.EncodeToString(data)
	if len(token) > MaxInviteBytes {
		return "", errors.New("invite token is too large")
	}
	return token, nil
}

// ParseInvite strictly decodes and validates an invite token.
func ParseInvite(raw string) (Invite, error) {
	token := strings.TrimSpace(raw)
	if token == "" {
		return Invite{}, errors.New("empty invite")
	}
	if len(token) > MaxInviteBytes {
		return Invite{}, errors.New("invite is too long")
	}
	body, ok := strings.CutPrefix(token, InvitePrefix)
	if !ok {
		return Invite{}, errors.New("invalid invite format")
	}
	decoded, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return Invite{}, errors.New("invalid or truncated invite")
	}
	var inv Invite
	dec := json.NewDecoder(bytes.NewReader(decoded))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&inv); err != nil {
		return Invite{}, errors.New("invalid or truncated invite")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Invite{}, errors.New("invalid invite trailing data")
	}
	if err := validateInvite(inv); err != nil {
		return Invite{}, err
	}
	return inv, nil
}

func validateInvite(inv Invite) error {
	if len(inv.Alternates) >= MaxAddresses {
		return errors.New("too many hub addresses")
	}
	seen := map[string]bool{}
	for _, address := range append([]string{inv.Address}, inv.Alternates...) {
		if seen[address] {
			return errors.New("duplicate hub address")
		}
		if err := validateAddress(address); err != nil {
			return err
		}
		seen[address] = true
	}
	if !ValidFingerprint(inv.Fingerprint) {
		return errors.New("invite has an invalid hub key fingerprint")
	}
	rawSecret, err := base64.RawURLEncoding.DecodeString(inv.Secret)
	if err != nil || len(rawSecret) < MinSecretBytes {
		return errors.New("invite has an invalid secret")
	}
	return nil
}

func validateAddress(address string) error {
	if hasBadAddressChar(address) {
		return errors.New("invite has an invalid hub address")
	}
	host, portText, err := net.SplitHostPort(address)
	if err != nil || host == "" || strings.Contains(host, "%") {
		return errors.New("invite has an invalid hub address")
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() != "" {
			return errors.New("invite has an invalid hub address")
		}
		unmapped := addr.Unmap()
		if unmapped.IsUnspecified() || unmapped.IsMulticast() {
			return errors.New("invite has an invalid hub address")
		}
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != portText {
		return errors.New("invite has an invalid hub port")
	}
	return nil
}

func hasBadAddressChar(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
			return true
		}
	}
	return false
}

// NewSecret generates a fresh 192-bit secret and returns (encodedSecret, sha256HexHash).
func NewSecret() (string, string, error) {
	buf := make([]byte, SecretBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", "", err
	}
	secret := base64.RawURLEncoding.EncodeToString(buf)
	return secret, HashSecret(secret), nil
}

// HashSecret hashes an invite secret with SHA-256 so the hub never stores the secret itself.
func HashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// MatchSecretHash compares a candidate secret against a stored SHA-256 hex digest in constant time.
func MatchSecretHash(secret, expectedHash string) bool {
	expected, err := hex.DecodeString(expectedHash)
	if err != nil || len(expected) != sha256.Size {
		return false
	}
	got := sha256.Sum256([]byte(secret))
	return subtle.ConstantTimeCompare(got[:], expected) == 1
}
