package mtls

import (
	"crypto/tls"
	"sync"
	"time"
)

// NewServerTLSConfig returns a config for http.Server.ServeTLS with empty
// certificate and key file names. It reads the server identity and client CA pool
// at creation and on the first handshake after each refreshInterval elapses.
// A non-positive interval checks the store on every handshake.
func NewServerTLSConfig(store *CertStore, refreshInterval time.Duration) *tls.Config {
	return newServerTLSConfig(newCertCache(store, refreshInterval, time.Now))
}

func newServerTLSConfig(cache certCache) *tls.Config {
	var mu sync.Mutex
	config := &tls.Config{
		ClientAuth: tls.RequireAndVerifyClientCert,
		// A session established under a previous CA must not be resumed.
		SessionTicketsDisabled: true,
	}
	config.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) {
		mu.Lock()
		cache.refresh()
		certs := cache.certs
		mu.Unlock()

		current := config.Clone()
		current.GetConfigForClient = nil
		current.Certificates = []tls.Certificate{certs.server}
		current.ClientCAs = certs.roots
		return current, nil
	}
	return config
}
