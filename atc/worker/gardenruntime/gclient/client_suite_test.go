package gclient_test

import (
	"crypto/x509"
	"time"

	"github.com/concourse/concourse/v8/mtls"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"testing"
)

func TestClient(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "GClient Suite")
}

func newCertStore() *mtls.CertStore {
	GinkgoHelper()
	now := time.Now()
	client, server, ca, err := mtls.GenerateServerAndClientCerts(now.Add(-time.Minute), now.Add(time.Hour))
	Expect(err).NotTo(HaveOccurred())
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	store := mtls.NewCertStore()
	store.Set(client, server, roots)
	return store
}
