package mtls

import (
	"crypto/tls"
	"errors"
	"net/http"
	"sync"
	"time"
)

var _ http.RoundTripper = (*Transport)(nil)

// Transport is an HTTPS RoundTripper that rotates its connection pool when
// it observes new credentials. Requests already using the old pool can finish.
type Transport struct {
	mu        sync.Mutex
	cache     certCache
	transport *http.Transport
}

// NewClientTransport clones base, defaulting to http.DefaultTransport.
// Leave DialTLS and DialTLSContext unset so the transport uses the rotating
// TLSClientConfig. It reads the store at creation and on the first request
// after each refreshInterval elapses.
// A non-positive interval checks the store on every request.
func NewClientTransport(store *CertStore, base *http.Transport, refreshInterval time.Duration) *Transport {
	return newClientTransport(newCertCache(store, refreshInterval, time.Now), base)
}

func newClientTransport(cache certCache, base *http.Transport) *Transport {
	if base == nil {
		base = http.DefaultTransport.(*http.Transport)
	}
	return &Transport{cache: cache, transport: cache.certs.clientTransport(base)}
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
	if t.cache.refresh() {
		old = t.transport
		t.transport = t.cache.certs.clientTransport(old)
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
