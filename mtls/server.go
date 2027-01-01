package mtls

import "crypto/tls"

// NewServerTLSConfig returns a config for http.Server.ServeTLS with empty
// certificate and key file names. It reads the server identity and client CA
// pool from the store on every handshake.
func NewServerTLSConfig(store *CertStore) *tls.Config {
	config := &tls.Config{
		ClientAuth: tls.RequireAndVerifyClientCert,
		// A session established under a previous CA must not be resumed.
		SessionTicketsDisabled: true,
	}
	config.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) {
		certs := store.current.Load()
		current := config.Clone()
		current.GetConfigForClient = nil
		current.Certificates = []tls.Certificate{certs.server}
		current.ClientCAs = certs.roots
		return current, nil
	}
	return config
}
