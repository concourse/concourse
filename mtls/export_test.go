package mtls

import (
	"crypto/tls"
	"net/http"
	"time"
)

func NewClientTransportWithClock(store *CertStore, base *http.Transport, interval time.Duration, now func() time.Time) *Transport {
	return newClientTransport(newCertCache(store, interval, now), base)
}

func NewServerTLSConfigWithClock(store *CertStore, interval time.Duration, now func() time.Time) *tls.Config {
	return newServerTLSConfig(newCertCache(store, interval, now))
}

func NewClientDialerWithClock(store *CertStore, interval time.Duration, now func() time.Time) *ClientDialer {
	return &ClientDialer{cache: newCertCache(store, interval, now)}
}
