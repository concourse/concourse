package mtlslifecycler_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"testing"
	"time"

	"code.cloudfoundry.org/lager/v3/lagertest"
	"github.com/concourse/concourse/v8/atc/component"
	"github.com/concourse/concourse/v8/atc/db/dbfakes"
	"github.com/concourse/concourse/v8/atc/mtlslifecycler"
	"github.com/concourse/concourse/v8/mtls"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestMTLSLifecycler(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "mTLS Lifecycler Suite")
}

var _ = Describe("Lifecycler.Run", func() {
	var (
		dbCerts    *dbfakes.FakeCertStore
		store      *mtls.CertStore
		lifecycler component.Runnable
	)

	BeforeEach(func() {
		dbCerts = new(dbfakes.FakeCertStore)
		store = mtls.NewCertStore()
		lifecycler = mtlslifecycler.NewLifecycler(lagertest.NewTestLogger("mtls"), dbCerts, store)
	})

	AfterEach(func() {
		Expect(dbCerts.GetCertsCallCount()).To(Equal(1))
		Expect(dbCerts.RotateCertsCallCount()).To(BeZero())
		Expect(dbCerts.DeleteExpiredCertsCallCount()).To(BeZero())
	})

	It("publishes the selected identities and shared roots", func() {
		client, server, roots := newCerts()
		dbCerts.GetCertsReturns(client, server, roots, nil)

		Expect(lifecycler.Run(context.Background())).To(Succeed())

		gotClient, gotServer, gotRoots := store.Get()
		Expect(gotClient.Leaf).To(BeIdenticalTo(client.Leaf))
		Expect(gotServer.Leaf).To(BeIdenticalTo(server.Leaf))
		Expect(gotRoots).To(BeIdenticalTo(roots))
	})

	It("preserves the published credentials when fetching or rotating fails", func() {
		client, server, roots := newCerts()
		store.Set(client, server, roots)
		fetchErr := errors.New("failed to fetch certificates")
		dbCerts.GetCertsReturns(tls.Certificate{}, tls.Certificate{}, nil, fetchErr)

		Expect(lifecycler.Run(context.Background())).To(MatchError(fetchErr))

		gotClient, gotServer, gotRoots := store.Get()
		Expect(gotClient.Leaf).To(BeIdenticalTo(client.Leaf))
		Expect(gotServer.Leaf).To(BeIdenticalTo(server.Leaf))
		Expect(gotRoots).To(BeIdenticalTo(roots))
	})
})

func newCerts() (tls.Certificate, tls.Certificate, *x509.CertPool) {
	expiry := time.Now().Add(4 * 24 * time.Hour)
	client := tls.Certificate{Leaf: &x509.Certificate{NotAfter: expiry}}
	server := tls.Certificate{Leaf: &x509.Certificate{NotAfter: expiry}}
	return client, server, x509.NewCertPool()
}
