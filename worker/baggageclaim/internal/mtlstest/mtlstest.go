// Package mtlstest provides isolated worker credentials for Baggageclaim tests.
package mtlstest

import (
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/concourse/concourse/v8/mtls"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type Workers struct {
	Store     *mtls.CertStore
	Transport *mtls.Transport
}

func New() *Workers {
	GinkgoHelper()
	now := time.Now()
	client, server, ca, err := mtls.GenerateServerAndClientCerts(now.Add(-time.Minute), now.Add(time.Hour))
	Expect(err).NotTo(HaveOccurred())
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	store := mtls.NewCertStore()
	store.Set(client, server, roots)

	transport := mtls.NewClientTransport(store, nil, 0)
	DeferCleanup(transport.CloseIdleConnections)
	return &Workers{Store: store, Transport: transport}
}

func (w *Workers) NewServer(handler http.Handler) *httptest.Server {
	GinkgoHelper()
	server := httptest.NewUnstartedServer(handler)
	server.TLS = mtls.NewServerTLSConfig(w.Store, 0)
	server.StartTLS()
	DeferCleanup(server.Close)
	return server
}
