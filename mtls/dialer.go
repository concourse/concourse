package mtls

import (
	"crypto/tls"
	"net"
	"sync"
	"time"
)

// ClientDialer authenticates dedicated connections, including hijacked Garden
// streams. An established connection keeps its credentials for its lifetime.
type ClientDialer struct {
	mu    sync.Mutex
	cache certCache
	base  *net.Dialer
}

// NewClientDialer checks for new credentials on the first dial after each
// refresh interval. A non-positive interval checks on every dial.
func NewClientDialer(store *CertStore, base *net.Dialer, refreshInterval time.Duration) *ClientDialer {
	return &ClientDialer{cache: newCertCache(store, refreshInterval, time.Now), base: base}
}

func (d *ClientDialer) Dial(network, address string) (net.Conn, error) {
	d.mu.Lock()
	d.cache.refresh()
	certs := d.cache.certs
	d.mu.Unlock()

	config := &tls.Config{NextProtos: []string{"http/1.1"}}
	certs.configureClient(config)
	dialer := tls.Dialer{NetDialer: d.base, Config: config}
	return dialer.Dial(network, address)
}
