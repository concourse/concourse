package mtls

import (
	"crypto/tls"
	"errors"
	"net/http"
	"sync"
	"time"
)

const defaultTLSHandshakeTimeout = 30 * time.Second

var _ http.RoundTripper = (*Transport)(nil)

// Transport is an HTTPS RoundTripper that rotates its connection pool when
// it observes new credentials. Requests already using the old pool can finish.
type Transport struct {
	mu        sync.Mutex
	store     *CertStore
	certs     *certSet
	transport *http.Transport
}

// NewClientTransport clones base, defaulting to http.DefaultTransport.
// The TLS handshake timeout defaults to 30 seconds if base is nil or
// its TLSHandshakeTimeout is zero.
// It checks the store on every request. Leave DialTLS and DialTLSContext
// unset so the transport uses the rotating TLSClientConfig.
func NewClientTransport(store *CertStore, base *http.Transport) *Transport {
	useDefaultTimeout := base == nil || base.TLSHandshakeTimeout == 0
	if base == nil {
		base = http.DefaultTransport.(*http.Transport)
	}
	certs := store.current.Load()
	t := certs.clientTransport(base)
	if useDefaultTimeout {
		t.TLSHandshakeTimeout = defaultTLSHandshakeTimeout
	}
	return &Transport{store: store, certs: certs, transport: t}
}

func (c *certSet) clientTransport(base *http.Transport) *http.Transport {
	t := base.Clone()
	if t.TLSClientConfig == nil {
		t.TLSClientConfig = &tls.Config{}
	}
	c.configureClient(t.TLSClientConfig)
	return t
}

func (c *certSet) configureClient(config *tls.Config) {
	config.Certificates = []tls.Certificate{c.client}
	config.GetClientCertificate = nil
	config.RootCAs = c.roots
	config.ServerName = serverName
	config.InsecureSkipVerify = false
	config.ClientSessionCache = nil
}

func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	// A redirect must never downgrade an authenticated request to HTTP.
	if req.URL.Scheme != "https" {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, errors.New("mTLS requires HTTPS")
	}
	return t.currentTransport().RoundTrip(req)
}

func (t *Transport) currentTransport() *http.Transport {
	t.mu.Lock()
	var old *http.Transport
	if certs := t.store.current.Load(); certs != t.certs {
		old = t.transport
		t.certs = certs
		t.transport = certs.clientTransport(old)
	}
	current := t.transport
	t.mu.Unlock()

	if old != nil {
		old.CloseIdleConnections()
	}
	return current
}

func (t *Transport) CloseIdleConnections() {
	t.mu.Lock()
	current := t.transport
	t.mu.Unlock()
	current.CloseIdleConnections()
}
