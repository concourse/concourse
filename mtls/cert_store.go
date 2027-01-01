package mtls

import (
	"crypto/tls"
	"crypto/x509"
	"sync/atomic"
)

// CertStore publishes a complete set of mTLS credentials in one operation.
// Initialize it with NewCertStore or Set before use. Treat the certificates,
// keys and root pool as immutable once published. To change trust, build a
// new pool or clone the current one and publish the replacement with Set.
type CertStore struct {
	current atomic.Pointer[certSet]
}

type certSet struct {
	client, server tls.Certificate
	roots          *x509.CertPool
}

// NewCertStore creates an emtpy store.
func NewCertStore() *CertStore {
	store := &CertStore{}
	return store
}

// Set replaces both identities and their trusted roots together.
// It panics if roots is nil.
func (s *CertStore) Set(client, server tls.Certificate, roots *x509.CertPool) {
	if roots == nil {
		panic("mtls: root pool must not be nil")
	}
	s.current.Store(&certSet{client: client, server: server, roots: roots})
}

// Get returns both identities and their trusted roots from a single update.
func (s *CertStore) Get() (client, server tls.Certificate, roots *x509.CertPool) {
	certs := s.current.Load()
	return certs.client, certs.server, certs.roots
}
