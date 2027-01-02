package profile

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log"
	"sync"
	"time"
)

// One pair per listener, including clients without SNI. Never mutate a
// certificate that a handshake might still be using.
func feedTLS(cert, key, host string, now func() time.Time) (*tls.Config, error) {
	load := func(t time.Time) (*tls.Certificate, error) {
		pair, err := tls.LoadX509KeyPair(cert, key)
		if err != nil {
			return nil, err
		}
		if pair.Leaf == nil {
			pair.Leaf, err = x509.ParseCertificate(pair.Certificate[0])
			if err != nil {
				return nil, err
			}
		}
		if t.Before(pair.Leaf.NotBefore) || !t.Before(pair.Leaf.NotAfter) {
			return nil, errors.New("subscription certificate outside validity period")
		}
		if host != "" {
			if err := pair.Leaf.VerifyHostname(host); err != nil {
				return nil, err
			}
		}
		return &pair, nil
	}

	var mu sync.Mutex
	checked := now()
	current, err := load(checked)
	if err != nil {
		return nil, err
	}
	get := func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		mu.Lock()
		defer mu.Unlock()
		t := now()
		if t.Sub(checked) >= 10*time.Second {
			checked = t
			next, err := load(t)
			if err == nil {
				current = next
			} else {
				log.Printf("subscription certificate reload failed: %v", err)
			}
		}
		if !t.Before(current.Leaf.NotAfter) {
			return nil, errors.New("subscription certificate expired")
		}
		return current, nil
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: get}, nil
}
