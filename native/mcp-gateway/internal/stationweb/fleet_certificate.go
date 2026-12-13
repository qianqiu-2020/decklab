//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationowner"
)

type localCertificate struct {
	mu     sync.Mutex
	folder string
	hosts  []string
	pair   *tls.Certificate
	root   []byte
}

func makeCertificate(hosts []string, issuer *tls.Certificate) ([]byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 159))
	if err != nil {
		return nil, err
	}
	now := time.Now()
	leaf := &x509.Certificate{SerialNumber: serial.Add(serial, big.NewInt(1)), Subject: pkix.Name{CommonName: "DeckLab Web"}, NotBefore: now.Add(-10 * time.Minute), NotAfter: now.Add(365 * 24 * time.Hour), BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	parent, signer := leaf, any(key)
	if issuer == nil {
		leaf.Subject.CommonName = "DeckLab Local CA"
		leaf.IsCA, leaf.MaxPathLenZero = true, true
		leaf.NotAfter = now.Add(3650 * 24 * time.Hour)
		leaf.KeyUsage, leaf.ExtKeyUsage = x509.KeyUsageCertSign|x509.KeyUsageCRLSign, nil
	} else {
		parent, signer = issuer.Leaf, issuer.PrivateKey
		if parent.NotAfter.Before(leaf.NotAfter) {
			leaf.NotAfter = parent.NotAfter
		}
		for _, host := range hosts {
			if ip := net.ParseIP(host); ip != nil {
				leaf.IPAddresses = append(leaf.IPAddresses, ip)
			} else {
				leaf.DNSNames = append(leaf.DNSNames, host)
			}
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, parent, &key.PublicKey, signer)
	if err != nil {
		return nil, err
	}
	pk, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	return append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pk})...), nil
}
func readPair(path string) (*tls.Certificate, error) {
	b, err := stationowner.ReadPrivate(path, 1<<20)
	if err != nil {
		return nil, err
	}
	pair, err := tls.X509KeyPair(b, b)
	if err != nil {
		return nil, err
	}
	pair.Leaf, err = x509.ParseCertificate(pair.Certificate[0])
	return &pair, err
}
func issuePair(path string, hosts []string, issuer *tls.Certificate) (*tls.Certificate, error) {
	data, err := makeCertificate(hosts, issuer)
	if err != nil {
		return nil, err
	}
	if err = stationowner.ReplacePrivate(path, data, nil); err != nil {
		return nil, err
	}
	return readPair(path)
}
func (c *localCertificate) load(ctx context.Context, hosts []string) error {
	if err := os.MkdirAll(c.folder, 0700); err != nil {
		return err
	}
	path := filepath.Join(c.folder, "issuer.pem")
	var guard *stationowner.Lock
	for {
		var err error
		guard, err = stationowner.AcquireFile(path + ".lock")
		if err == nil {
			break
		}
		if !errors.Is(err, stationowner.ErrBusy) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(40 * time.Millisecond):
		}
	}
	defer guard.Close()
	issuer, err := readPair(path)
	if errors.Is(err, os.ErrNotExist) {
		issuer, err = issuePair(path, nil, nil)
	}
	if err != nil {
		return err
	}
	if !issuer.Leaf.IsCA || !issuer.Leaf.NotAfter.After(time.Now()) || issuer.Leaf.NotBefore.After(time.Now()) {
		return errors.New("invalid Web issuer")
	}
	slices.Sort(hosts)
	hosts = slices.Compact(hosts)
	path = filepath.Join(c.folder, "server.pem")
	pair, err := readPair(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if pair == nil || pair.Leaf.CheckSignatureFrom(issuer.Leaf) != nil || pair.Leaf.NotBefore.After(time.Now()) || !pair.Leaf.NotAfter.After(time.Now().Add(30*24*time.Hour)) ||
		len(hosts) != len(pair.Leaf.DNSNames)+len(pair.Leaf.IPAddresses) || slices.ContainsFunc(hosts, func(host string) bool { return pair.Leaf.VerifyHostname(host) != nil }) {
		pair, err = issuePair(path, hosts, issuer)
		if err != nil {
			return err
		}
	}
	c.hosts, c.pair, c.root = hosts, pair, issuer.Leaf.Raw
	return nil
}
func (c *localCertificate) get(ctx context.Context, address string) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if address != "" && !slices.Contains(c.hosts, address) {
		// A new destination on a wildcard listener must come from the local
		// socket, never the browser's Host or TLS SNI.
		if err := c.load(ctx, append(slices.Clone(c.hosts), address)); err != nil {
			return nil, err
		}
	}
	return c.pair, nil
}
func (c *localCertificate) authority() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.root
}
