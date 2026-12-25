package proxy

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"sync"
	"time"
)

const (
	// maxVerified bounds the answers kept.
	maxVerified = 1000
	// verifyTimeout is how long a connection waits for one. The system may look for
	// a missing certificate on the network.
	verifyTimeout = 200 * time.Millisecond
)

// A verifier tells whether the system trusts the certificate of a target. It is
// for the record: nothing is refused.
type verifier struct {
	mu    sync.Mutex
	known map[verified]*verdict
}

type verified struct {
	hash [32]byte
	name string
}

type verdict struct {
	done    chan struct{}
	problem string
}

// start checks a certificate, once. The answer is given by [verdict.wait].
func (v *verifier) start(state *tls.ConnectionState, name string) *verdict {
	if state == nil || len(state.PeerCertificates) == 0 {
		return nil
	}
	key := verified{sha256.Sum256(state.PeerCertificates[0].Raw), name}
	v.mu.Lock()
	defer v.mu.Unlock()
	if d := v.known[key]; d != nil {
		return d
	}
	if v.known == nil || len(v.known) >= maxVerified {
		v.known = map[verified]*verdict{}
	}
	d := &verdict{done: make(chan struct{})}
	v.known[key] = d
	certificates := state.PeerCertificates
	go func() {
		defer close(d.done)
		others := x509.NewCertPool()
		for _, c := range certificates[1:] {
			others.AddCert(c)
		}
		if _, err := certificates[0].Verify(x509.VerifyOptions{DNSName: name, Intermediates: others}); err != nil {
			d.problem = err.Error()
		}
	}()
	return d
}

// wait returns what is wrong with the certificate, or nil when it takes too long.
func (d *verdict) wait() *string {
	if d == nil {
		return nil
	}
	select {
	case <-d.done:
		return &d.problem
	case <-time.After(verifyTimeout):
		return nil
	}
}
