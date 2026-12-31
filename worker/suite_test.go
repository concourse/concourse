package worker_test

import (
	"crypto/x509"
	"testing"
	"time"

	"github.com/concourse/concourse/v8/mtls"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/ghttp"
)

func TestWorker(t *testing.T) {
	SetDefaultEventuallyTimeout(time.Minute)

	RegisterFailHandler(Fail)
	RunSpecs(t, "Worker Suite")
}

func newCertStore() *mtls.CertStore {
	GinkgoHelper()
	now := time.Now()
	client, server, ca, err := mtls.GenerateServerAndClientCerts(now.Add(-time.Minute), now.Add(time.Hour))
	Expect(err).NotTo(HaveOccurred())
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	certStore := mtls.NewCertStore()
	certStore.Set(client, server, roots)

	return certStore
}

func newMTLSServer(store *mtls.CertStore) *ghttp.Server {
	GinkgoHelper()
	server := ghttp.NewUnstartedServer()
	server.HTTPTestServer.TLS = mtls.NewServerTLSConfig(store, 0)
	server.HTTPTestServer.StartTLS()
	return server
}
