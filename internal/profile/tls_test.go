package profile

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestFeedTLSRotation(t *testing.T) {
	d := t.TempDir()
	cert, key := filepath.Join(d, "fullchain.pem"), filepath.Join(d, "privkey.pem")
	start := time.Now().UTC().Truncate(time.Second)
	clock := start
	now := func() time.Time { return clock }
	const host = "127.0.0.1"
	issue := func(n int64, name string, from, until time.Time) ([]byte, []byte) {
		t.Helper()
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		leaf := &x509.Certificate{SerialNumber: big.NewInt(n), IPAddresses: []net.IP{net.ParseIP(name)}, NotBefore: from, NotAfter: until}
		der, err := x509.CreateCertificate(rand.Reader, leaf, leaf, &k.PublicKey, k)
		if err != nil {
			t.Fatal(err)
		}
		private, err := x509.MarshalECPrivateKey(k)
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: private})
	}
	put := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path+".new", data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".new", path); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := feedTLS(cert, key, host, now); err == nil {
		t.Fatal("missing pair accepted")
	}
	end := start.Add(time.Hour)
	a, ak := issue(1, host, start, end)
	b, bk := issue(2, host, start, end)
	put(cert, a)
	put(key, ak)
	cfg, err := feedTLS(cert, key, host, now)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MinVersion != tls.VersionTLS12 || len(cfg.Certificates) != 0 {
		t.Fatal("unexpected TLS defaults or static certificate")
	}
	get := func(n int64) *tls.Certificate {
		x, err := cfg.GetCertificate(&tls.ClientHelloInfo{})
		if err != nil || x.Leaf.SerialNumber.Int64() != n {
			t.Errorf("expected certificate %d; err=%v", n, err)
		}
		return x
	}
	old := get(1)
	put(key, bk)
	clock = clock.Add(10 * time.Second)
	get(1)
	put(cert, b)
	get(1)
	clock = clock.Add(10 * time.Second)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() { get(2) })
	}
	wg.Wait()
	if old.Leaf.SerialNumber.Int64() != 1 {
		t.Fatal("old certificate mutated")
	}
	bad, wrong := issue(3, "127.0.0.2", start, end)
	future, later := issue(4, host, end, end.Add(time.Hour))
	for _, pair := range [][2][]byte{{bad, wrong}, {future, later}, {nil, nil}} {
		put(cert, pair[0])
		put(key, pair[1])
		clock = clock.Add(10 * time.Second)
		get(2)
		if _, err := feedTLS(cert, key, host, now); err == nil {
			t.Fatal("invalid startup pair accepted")
		}
	}
	clock = end
	if _, err := cfg.GetCertificate(nil); err == nil {
		t.Fatal("expired fallback accepted")
	}
	put(cert, future)
	put(key, later)
	clock = clock.Add(10 * time.Second)
	get(4)
}
