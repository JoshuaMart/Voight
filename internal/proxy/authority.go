package proxy

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/netip"
	"strings"
	"sync"
	"time"
)

const (
	authorityLife = 10 * 365 * 24 * time.Hour
	// leafLife is under the 398 days from which browsers refuse a certificate.
	leafLife = 390 * 24 * time.Hour
	// clockSkew dates the certificates back, for clocks that run late.
	clockSkew = 24 * time.Hour
	// maxLeaves bounds the certificates kept: a page may name any number of hosts.
	maxLeaves = 1000
)

// An Authority makes the certificates that the proxy shows to the browser in the
// name of the targets.
type Authority struct {
	certificate *x509.Certificate
	key         *ecdsa.PrivateKey
	leafKey     *ecdsa.PrivateKey // shared by the leaves, and never written

	mu     sync.Mutex
	leaves map[string]*tls.Certificate
}

// NewAuthority makes an authority. [Authority.PEM] is what to keep of it.
func NewAuthority() (*Authority, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return nil, err
	}
	id := sha256.Sum256(public)
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: serial(),
		// The name tells two installations apart in the list of a browser.
		Subject:   pkix.Name{Organization: []string{"Voight"}, CommonName: "Voight " + hex.EncodeToString(id[:4])},
		NotBefore: now.Add(-clockSkew), NotAfter: now.Add(authorityLife),
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		IsCA:     true, BasicConstraintsValid: true, MaxPathLenZero: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	return newAuthority(der, key)
}

func newAuthority(der []byte, key *ecdsa.PrivateKey) (*Authority, error) {
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	return &Authority{certificate: certificate, key: key, leafKey: leafKey, leaves: map[string]*tls.Certificate{}}, nil
}

// ParseAuthority reads what [Authority.PEM] returned.
func ParseAuthority(content []byte) (*Authority, error) {
	var der []byte
	var key *ecdsa.PrivateKey
	for block, rest := pem.Decode(content); block != nil; block, rest = pem.Decode(rest) {
		switch block.Type {
		case "CERTIFICATE":
			der = block.Bytes
		case "PRIVATE KEY":
			parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
			if err != nil {
				return nil, err
			}
			key, _ = parsed.(*ecdsa.PrivateKey)
		}
	}
	if der == nil || key == nil {
		return nil, errors.New("no certificate authority of Voight in this file")
	}
	a, err := newAuthority(der, key)
	if err != nil {
		return nil, err
	}
	if !key.PublicKey.Equal(a.certificate.PublicKey) {
		return nil, errors.New("the key is not that of the certificate")
	}
	return a, nil
}

// PEM is the certificate with its private key.
func (a *Authority) PEM() ([]byte, error) {
	key, err := x509.MarshalPKCS8PrivateKey(a.key)
	if err != nil {
		return nil, err
	}
	return append(a.CertificatePEM(), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})...), nil
}

// CertificatePEM is the certificate alone, to give to a browser.
func (a *Authority) CertificatePEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: a.certificate.Raw})
}

// Name is that of the certificate in the list of a browser.
func (a *Authority) Name() string { return a.certificate.Subject.CommonName }

// Fingerprint is the SHA-256 of the certificate, as browsers show it.
func (a *Authority) Fingerprint() string {
	hash := sha256.Sum256(a.certificate.Raw)
	return strings.ToUpper(strings.ReplaceAll(fmt.Sprintf("% x", hash), " ", ":"))
}

// KeyHash is the SHA-256 of the public key in base64, which Chrome takes to trust
// the authority for one run.
func (a *Authority) KeyHash() string {
	hash := sha256.Sum256(a.certificate.RawSubjectPublicKeyInfo)
	return base64.StdEncoding.EncodeToString(hash[:])
}

// Leaf returns a certificate for a host, a name or an address.
func (a *Authority) Leaf(host string) (*tls.Certificate, error) {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	if leaf := a.leaves[host]; leaf != nil && now.Before(leaf.Leaf.NotAfter.Add(-clockSkew)) {
		return leaf, nil
	}
	template := &x509.Certificate{
		SerialNumber: serial(),
		Subject:      pkix.Name{Organization: []string{"Voight"}},
		NotBefore:    now.Add(-clockSkew), NotAfter: now.Add(leafLife),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	if address, err := netip.ParseAddr(host); err == nil {
		template.IPAddresses = append(template.IPAddresses, address.Unmap().AsSlice())
	} else {
		template.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, a.certificate, &a.leafKey.PublicKey, a.key)
	if err != nil {
		return nil, fmt.Errorf("certificate for %q: %w", host, err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("certificate for %q: %w", host, err)
	}
	// The authority goes with it, for a browser told to trust its key.
	leaf := &tls.Certificate{Certificate: [][]byte{der, bytes.Clone(a.certificate.Raw)}, PrivateKey: a.leafKey, Leaf: parsed}
	if len(a.leaves) >= maxLeaves {
		for name := range a.leaves { // any of them: it can be made again
			delete(a.leaves, name)
			break
		}
	}
	a.leaves[host] = leaf
	return leaf, nil
}

func serial() *big.Int {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		panic(err) // the system has no randomness: nothing can be safe
	}
	return n.Add(n, big.NewInt(1))
}
