package mtls

import (
	"crypto/tls"
	"net"
)

// ClientDialer authenticates dedicated connections, including hijacked Garden
// streams. An established connection keeps its credentials for its lifetime.
type ClientDialer struct {
	store *CertStore
	base  *net.Dialer
}

// NewClientDialer returns a dialer that reads the current credentials on every dial.
func NewClientDialer(store *CertStore, base *net.Dialer) *ClientDialer {
	return &ClientDialer{store: store, base: base}
}

func (d *ClientDialer) Dial(network, address string) (net.Conn, error) {
	config := &tls.Config{NextProtos: []string{"http/1.1"}}
	d.store.current.Load().configureClient(config)
	dialer := tls.Dialer{NetDialer: d.base, Config: config}
	return dialer.Dial(network, address)
}
