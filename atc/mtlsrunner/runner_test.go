package mtlsrunner_test

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"os"
	"testing"
	"time"

	"code.cloudfoundry.org/clock/fakeclock"
	"code.cloudfoundry.org/lager/v3/lagertest"
	"github.com/concourse/concourse/v8/atc/db/dbfakes"
	"github.com/concourse/concourse/v8/atc/mtlsrunner"
	"github.com/concourse/concourse/v8/mtls"
	"github.com/tedsuo/ifrit"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestMTLSRunner(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "mTLS Runner Suite")
}

var _ = Describe("Runner", func() {
	const interval = 12 * time.Hour

	var (
		dbCerts        *dbfakes.FakeCertStore
		client, server tls.Certificate
		roots          *x509.CertPool
	)

	BeforeEach(func() {
		dbCerts = new(dbfakes.FakeCertStore)
		var ca *x509.Certificate
		var err error
		client, server, ca, err = mtls.GenerateServerAndClientCerts(time.Now(), time.Now().Add(4*24*time.Hour))
		Expect(err).NotTo(HaveOccurred())
		roots = x509.NewCertPool()
		roots.AddCert(ca)
		dbCerts.GetCertsReturns(client, server, roots, nil)
	})

	AfterEach(func() {
		Expect(dbCerts.RotateCertsCallCount()).To(BeZero())
	})

	startATC := func() (*mtls.CertStore, *fakeclock.FakeClock) {
		GinkgoHelper()
		store := mtls.NewCertStore()
		clock := fakeclock.NewFakeClock(time.Now())
		runner := mtlsrunner.NewRunner(lagertest.NewTestLogger("mtls"), clock, dbCerts, store)
		Expect(runner.Refresh()).To(Succeed())

		process := ifrit.Background(runner)
		DeferCleanup(func() {
			process.Signal(os.Interrupt)
			Eventually(process.Wait()).Should(Receive(BeNil()))
			Expect(clock.WatcherCount()).To(BeZero())
		})
		Eventually(process.Ready()).Should(BeClosed())
		return store, clock
	}

	expectCredentials := func(store *mtls.CertStore, client, server tls.Certificate, roots *x509.CertPool) {
		GinkgoHelper()
		Eventually(func(g Gomega) {
			gotClient, gotServer, gotRoots := store.Get()
			g.Expect(gotClient.Leaf).To(BeIdenticalTo(client.Leaf))
			g.Expect(gotServer.Leaf).To(BeIdenticalTo(server.Leaf))
			g.Expect(gotRoots).To(BeIdenticalTo(roots))
		}).Should(Succeed())
	}

	expectRefreshAfter := func(clock *fakeclock.FakeClock, delay time.Duration) {
		GinkgoHelper()
		calls := dbCerts.GetCertsCallCount()
		clock.Increment(delay - time.Nanosecond)
		Expect(clock.WatcherCount()).To(Equal(1))
		Expect(dbCerts.GetCertsCallCount()).To(Equal(calls))

		clock.Increment(time.Nanosecond)
		Eventually(clock.WatcherCount).Should(Equal(1))
		Expect(dbCerts.GetCertsCallCount()).To(Equal(calls + 1))
	}

	It("returns the initial fetch error to the ATC", func() {
		fetchErr := errors.New("failed to fetch certificates")
		dbCerts.GetCertsReturns(tls.Certificate{}, tls.Certificate{}, nil, fetchErr)
		runner := mtlsrunner.NewRunner(lagertest.NewTestLogger("mtls"), fakeclock.NewFakeClock(time.Now()), dbCerts, mtls.NewCertStore())
		Expect(runner.Refresh()).To(MatchError(fetchErr))
		Expect(dbCerts.DeleteExpiredCertsCallCount()).To(BeZero())
	})

	It("deletes expired certificates after each scheduled refresh and skips startup", func() {
		_, clock := startATC()
		Expect(dbCerts.DeleteExpiredCertsCallCount()).To(BeZero())

		expectRefreshAfter(clock, interval)
		Expect(dbCerts.DeleteExpiredCertsCallCount()).To(Equal(1))
		expectRefreshAfter(clock, interval)
		Expect(dbCerts.DeleteExpiredCertsCallCount()).To(Equal(2))
	})

	It("keeps the refreshed credentials and normal interval when deleting expired certificates fails", func() {
		store, clock := startATC()
		newRoots := roots.Clone()
		dbCerts.GetCertsReturns(client, server, newRoots, nil)
		dbCerts.DeleteExpiredCertsReturns(errors.New("cleanup failed"))

		expectRefreshAfter(clock, interval)
		Expect(dbCerts.DeleteExpiredCertsCallCount()).To(Equal(1))
		expectCredentials(store, client, server, newRoots)

		expectRefreshAfter(clock, interval)
		Expect(dbCerts.DeleteExpiredCertsCallCount()).To(Equal(2))
	})

	It("refreshes the shared roots and then switches identities independently on each ATC", func() {
		first, firstClock := startATC()
		second, secondClock := startATC()
		Expect(dbCerts.GetCertsCallCount()).To(Equal(2))

		newClient, newServer, newCA, err := mtls.GenerateServerAndClientCerts(time.Now(), time.Now().Add(45*24*time.Hour))
		Expect(err).NotTo(HaveOccurred())
		overlap := roots.Clone()
		overlap.AddCert(newCA)
		dbCerts.GetCertsReturns(client, server, overlap, nil)

		expectRefreshAfter(firstClock, interval)
		expectCredentials(first, client, server, overlap)
		expectCredentials(second, client, server, roots)

		expectRefreshAfter(secondClock, interval)
		expectCredentials(second, client, server, overlap)

		dbCerts.GetCertsReturns(newClient, newServer, overlap, nil)
		expectRefreshAfter(secondClock, interval)
		expectCredentials(second, newClient, newServer, overlap)
		expectCredentials(first, client, server, overlap)

		expectRefreshAfter(firstClock, interval)
		expectCredentials(first, newClient, newServer, overlap)
		Expect(dbCerts.GetCertsCallCount()).To(Equal(6))
	})

	It("keeps the published credentials and retries every five minutes until refresh succeeds", func() {
		store, clock := startATC()
		dbCerts.GetCertsReturns(tls.Certificate{}, tls.Certificate{}, nil, errors.New("unavailable"))
		expectRefreshAfter(clock, interval)
		expectRefreshAfter(clock, 5*time.Minute)
		expectCredentials(store, client, server, roots)
		Expect(dbCerts.DeleteExpiredCertsCallCount()).To(BeZero())

		newRoots := roots.Clone()
		dbCerts.GetCertsReturns(client, server, newRoots, nil)
		expectRefreshAfter(clock, 5*time.Minute)
		expectCredentials(store, client, server, newRoots)
		Expect(dbCerts.DeleteExpiredCertsCallCount()).To(Equal(1))
		expectRefreshAfter(clock, interval)
	})

	It("stops while waiting to retry a failed refresh", func() {
		_, clock := startATC()
		dbCerts.GetCertsReturns(tls.Certificate{}, tls.Certificate{}, nil, errors.New("unavailable"))
		expectRefreshAfter(clock, interval)
		// startATC's cleanup signals the runner and verifies the timer is stopped.
	})
})
