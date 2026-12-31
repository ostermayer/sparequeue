package pool

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"math/big"
	"net"
	"testing"
	"time"
)

// listenAgain takes a port a second time. Another program can hold it for a
// moment, because the system hands out free ports to everyone.
func listenAgain(t *testing.T, addr string) net.Listener {
	t.Helper()
	var err error
	for range 50 {
		var l net.Listener
		if l, err = net.Listen("tcp", addr); err == nil {
			return l
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal(err)
	return nil
}

func joinAndApprove(ctx context.Context, store *Store, reserved []string, now time.Time, workerState, token, desiredName string) (Joined, error) {
	res, err := StartJoin(ctx, workerState, token, desiredName)
	if err != nil {
		return Joined{}, err
	}
	if res.Joined != nil {
		return *res.Joined, nil
	}
	if _, _, err := store.AcceptPending(res.Pending.WorkerName, res.Pending.Code, reserved, now); err != nil {
		return Joined{}, err
	}
	st, j, err := PollPending(ctx, workerState)
	if err != nil {
		return Joined{}, err
	}
	if st != "approved" {
		return Joined{}, ErrJoinRefused
	}
	return j, nil
}

func makeECDSACert(t *testing.T) tls.Certificate {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}
}
