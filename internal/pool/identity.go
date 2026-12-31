package pool

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"time"

	"github.com/ostermayer/sparequeue/internal/files"
)

const (
	fingerprintHexLen = sha256.Size * 2
	maxKeyFileBytes   = 8 << 10
)

// Key is an Ed25519 identity with its in-memory self-signed TLS certificate and pinned fingerprint.
type Key struct {
	Private     ed25519.PrivateKey
	Public      ed25519.PublicKey
	Cert        tls.Certificate
	Fingerprint string
}

// LoadKey loads an existing Ed25519 private key from path without creating one.
func LoadKey(path, commonName string, serverAuth bool) (*Key, error) {
	data, err := readPrivateKeyFile(path)
	if err != nil {
		return nil, err
	}
	priv, err := parsePrivateKeyPEM(data)
	if err != nil {
		return nil, fmt.Errorf("read key %s: %w", path, err)
	}
	return buildKey(priv, commonName, serverAuth)
}

// LoadOrCreateKey loads an Ed25519 private key from path or generates and saves a new one.
func LoadOrCreateKey(path, commonName string, serverAuth bool) (*Key, error) {
	key, err := LoadKey(path, commonName, serverAuth)
	if err == nil || !errors.Is(err, os.ErrNotExist) {
		return key, err
	}
	return CreateKey(path, commonName, serverAuth)
}

func readPrivateKeyFile(path string) ([]byte, error) {
	f, err := files.OpenOwned(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("key %s must have mode 0600", path)
	}
	if info.Size() > maxKeyFileBytes {
		return nil, fmt.Errorf("key %s is too large", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxKeyFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxKeyFileBytes {
		return nil, fmt.Errorf("key %s is too large", path)
	}
	return data, nil
}

func generateKey(commonName string, serverAuth bool) (*Key, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return buildKey(priv, commonName, serverAuth)
}

func writeKey(path string, priv ed25519.PrivateKey) error {
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return err
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	return files.Write(path, pemBytes)
}

// CreateKey generates a fresh Ed25519 private key and saves it atomically with mode 0600.
func CreateKey(path, commonName string, serverAuth bool) (*Key, error) {
	key, err := generateKey(commonName, serverAuth)
	if err != nil {
		return nil, err
	}
	if err := writeKey(path, key.Private); err != nil {
		return nil, err
	}
	return key, nil
}

func parsePrivateKeyPEM(data []byte) (ed25519.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("invalid PEM key")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	priv, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("expected an Ed25519 private key")
	}
	return priv, nil
}

// The certificate only carries the Ed25519 key for TLS 1.3; both peers pin the public key fingerprint.
func buildKey(priv ed25519.PrivateKey, commonName string, serverAuth bool) (*Key, error) {
	pub := priv.Public().(ed25519.PublicKey)
	fp, err := PublicKeyFingerprint(pub)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	extUsage := x509.ExtKeyUsageClientAuth
	if serverAuth {
		extUsage = x509.ExtKeyUsageServerAuth
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(10 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{extUsage},
		BasicConstraintsValid: true,
	}
	certDER, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(certDER)
	if err != nil {
		return nil, err
	}
	return &Key{
		Private:     priv,
		Public:      pub,
		Cert:        tls.Certificate{Certificate: [][]byte{certDER}, PrivateKey: priv, Leaf: leaf},
		Fingerprint: fp,
	}, nil
}

// PublicKeyFingerprint returns the lowercase hex SHA-256 of the PKIX-encoded Ed25519 public key.
func PublicKeyFingerprint(pub ed25519.PublicKey) (string, error) {
	if len(pub) != ed25519.PublicKeySize {
		return "", errors.New("invalid Ed25519 public key")
	}
	spki, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(spki)
	return hex.EncodeToString(sum[:]), nil
}

// PeerFingerprint extracts the Ed25519 public key and fingerprint from a presented TLS certificate.
func PeerFingerprint(rawCerts [][]byte) (ed25519.PublicKey, string, error) {
	if len(rawCerts) == 0 {
		return nil, "", errors.New("missing peer certificate")
	}
	cert, err := x509.ParseCertificate(rawCerts[0])
	if err != nil {
		return nil, "", err
	}
	pub, ok := cert.PublicKey.(ed25519.PublicKey)
	if !ok {
		return nil, "", errors.New("peer key is not Ed25519")
	}
	fp, err := PublicKeyFingerprint(pub)
	return pub, fp, err
}

// ValidFingerprint reports whether fp is a 64-character lowercase hex SHA-256 digest.
func ValidFingerprint(fp string) bool {
	if len(fp) != fingerprintHexLen {
		return false
	}
	for i := range len(fp) {
		c := fp[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// EqualFingerprint compares two hex SHA-256 fingerprints in constant time.
func EqualFingerprint(a, b string) bool {
	if !ValidFingerprint(a) || !ValidFingerprint(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
