package mtls_test

import (
	"crypto/tls"
	"crypto/x509"
	"testing"
	"time"

	"github.com/concourse/concourse/v8/mtls"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestMTLS(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "mTLS Suite")
}

func newStore() *mtls.CertStore {
	GinkgoHelper()
	client, server, ca := newCerts()
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	cs := mtls.NewCertStore()
	cs.Set(client, server, roots)
	return cs
}

func newCerts() (tls.Certificate, tls.Certificate, *x509.Certificate) {
	GinkgoHelper()
	now := time.Now()
	client, server, ca, err := mtls.GenerateServerAndClientCerts(now.Add(-time.Minute), now.Add(time.Hour))
	Expect(err).NotTo(HaveOccurred())
	return client, server, ca
}
