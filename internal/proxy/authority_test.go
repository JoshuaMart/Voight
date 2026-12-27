package proxy

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func roots(a *Authority) *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(a.CertificatePEM())
	return pool
}

func TestAuthority(t *testing.T) {
	a := must[*Authority](t)(NewAuthority())
	content := must[[]byte](t)(a.PEM())
	again := must[*Authority](t)(ParseAuthority(content))
	if again.Fingerprint() != a.Fingerprint() || again.KeyHash() != a.KeyHash() || again.Name() != a.Name() || !strings.HasPrefix(a.Name(), "Voight ") {
		t.Errorf("got %s, %s", again.Name(), again.Fingerprint())
	}
	if bytes.Contains(a.CertificatePEM(), []byte("PRIVATE")) {
		t.Error("the key goes with the certificate")
	}
	for _, host := range []string{"lab.test", "LAB.test.", "with_underscore.lab.test", "127.0.0.1", "::1"} {
		leaf := must[*tls.Certificate](t)(again.Leaf(host))
		name := strings.ToLower(strings.TrimSuffix(host, "."))
		if _, err := leaf.Leaf.Verify(x509.VerifyOptions{DNSName: name, Roots: roots(a)}); err != nil {
			t.Errorf("%s: %v", host, err)
		}
		if len(leaf.Certificate) != 2 || !bytes.Equal(leaf.Certificate[1], a.certificate.Raw) {
			t.Errorf("%s: the authority is not with it, for a browser that trusts its key alone", host)
		}
		// Browsers refuse more than 398 days, and a certificate that starts later
		// than their clock.
		if life := leaf.Leaf.NotAfter.Sub(leaf.Leaf.NotBefore); life > 398*24*time.Hour || time.Since(leaf.Leaf.NotBefore) < time.Hour {
			t.Errorf("%s: from %v to %v", host, leaf.Leaf.NotBefore, leaf.Leaf.NotAfter)
		}
	}
	if first, second := must[*tls.Certificate](t)(a.Leaf("a")), must[*tls.Certificate](t)(a.Leaf("A.")); first != second {
		t.Error("the certificate of a host is made twice")
	}
	other := must[*Authority](t)(NewAuthority())
	if other.Name() == a.Name() || other.Fingerprint() == a.Fingerprint() {
		t.Error("two authorities have the same name")
	}
}

// A daemon may run for longer than its certificates last.
func TestLeafIsRenewed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := must[*Authority](t)(NewAuthority())
		first := must[*tls.Certificate](t)(a.Leaf("lab.test"))
		time.Sleep(leafLife - clockSkew - time.Minute)
		if must[*tls.Certificate](t)(a.Leaf("lab.test")) != first {
			t.Error("it is made twice")
		}
		time.Sleep(time.Minute)
		if again := must[*tls.Certificate](t)(a.Leaf("lab.test")); time.Until(again.Leaf.NotAfter) < leafLife {
			t.Errorf("it ends on %v", again.Leaf.NotAfter)
		}
	})
}

func TestParseAuthorityRefuses(t *testing.T) {
	a, b := must[*Authority](t)(NewAuthority()), must[*Authority](t)(NewAuthority())
	key := must[[]byte](t)(b.PEM())
	key = key[bytes.Index(key, []byte("-----BEGIN PRIVATE")):]
	for name, content := range map[string][]byte{
		"nothing": nil, "a certificate alone": a.CertificatePEM(), "a key alone": key, "the key of another": append(a.CertificatePEM(), key...),
	} {
		if _, err := ParseAuthority(content); err == nil {
			t.Errorf("%s is accepted", name)
		}
	}
}

func TestLeavesAreBounded(t *testing.T) {
	a := must[*Authority](t)(NewAuthority())
	for i := range maxLeaves + 50 {
		must[*tls.Certificate](t)(a.Leaf(fmt.Sprintf("h%d.test", i)))
	}
	if len(a.leaves) > maxLeaves {
		t.Errorf("%d certificates are kept", len(a.leaves))
	}
}
