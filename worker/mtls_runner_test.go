package worker_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"os"
	"time"

	"code.cloudfoundry.org/clock/fakeclock"
	"code.cloudfoundry.org/lager/v3/lagertest"
	"github.com/concourse/concourse/v8/mtls"
	"github.com/concourse/concourse/v8/worker"
	"github.com/concourse/concourse/v8/worker/workerfakes"
	"github.com/tedsuo/ifrit"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("MTLS Runner", func() {
	const interval = 6 * time.Hour

	var (
		tsaClient *workerfakes.FakeTSAClient
		store     *mtls.CertStore
		clock     *fakeclock.FakeClock
		process   ifrit.Process

		oldClient = tls.Certificate{Certificate: [][]byte{[]byte("old client")}}
		oldServer = tls.Certificate{Certificate: [][]byte{[]byte("old server")}}
		oldRoots  = x509.NewCertPool()
		newClient = tls.Certificate{Certificate: [][]byte{[]byte("new client")}}
		newServer = tls.Certificate{Certificate: [][]byte{[]byte("new server")}}
		newRoots  = x509.NewCertPool()
	)

	BeforeEach(func() {
		clock = fakeclock.NewFakeClock(time.Now())
		store = mtls.NewCertStore()
		tsaClient = new(workerfakes.FakeTSAClient)
		tsaClient.GetMTLSCertsReturnsOnCall(0, oldClient, oldServer, oldRoots, nil)
		tsaClient.GetMTLSCertsReturns(newClient, newServer, newRoots, nil)
	})

	JustBeforeEach(func() {
		logger := lagertest.NewTestLogger("mtls-runner")
		process = ifrit.Background(worker.NewMTLSRunner(logger, clock, interval, tsaClient, store))
	})

	AfterEach(func() {
		process.Signal(os.Interrupt)
		Eventually(process.Wait(), time.Second).Should(Receive(BeNil()))
		Expect(clock.WatcherCount()).To(BeZero())
	})

	expectRefreshAfter := func(delay time.Duration) {
		GinkgoHelper()
		calls := tsaClient.GetMTLSCertsCallCount()
		clock.Increment(delay - time.Nanosecond)
		Expect(clock.WatcherCount()).To(Equal(1))
		Expect(tsaClient.GetMTLSCertsCallCount()).To(Equal(calls))

		clock.Increment(time.Nanosecond)
		Eventually(clock.WatcherCount, time.Second).Should(Equal(1))
		Expect(tsaClient.GetMTLSCertsCallCount()).To(Equal(calls + 1))
	}

	It("publishes both identities and the trusted roots before becoming ready", func() {
		Eventually(process.Ready()).Should(BeClosed())
		Expect(tsaClient.GetMTLSCertsCallCount()).To(Equal(1))
		client, server, roots := store.Get()
		Expect(client).To(Equal(oldClient))
		Expect(server).To(Equal(oldServer))
		Expect(roots).To(BeIdenticalTo(oldRoots))
	})

	Context("when the first certificate request fails", func() {
		BeforeEach(func() {
			tsaClient.GetMTLSCertsReturnsOnCall(0, tls.Certificate{}, tls.Certificate{}, nil, errors.New("unavailable"))
		})

		It("waits for a successful retry before becoming ready", func() {
			Eventually(clock.WatcherCount, time.Second).Should(Equal(1))
			Expect(process.Ready()).NotTo(BeClosed())
			clock.Increment(5 * time.Second)
			Eventually(process.Ready(), time.Second).Should(BeClosed())
			Expect(tsaClient.GetMTLSCertsCallCount()).To(Equal(2))
			client, server, roots := store.Get()
			Expect(client).To(Equal(newClient))
			Expect(server).To(Equal(newServer))
			Expect(roots).To(BeIdenticalTo(newRoots))
		})
	})

	It("replaces both identities and the trusted roots and keeps refreshing", func() {
		Eventually(process.Ready()).Should(BeClosed())
		expectRefreshAfter(interval)
		expectRefreshAfter(interval)
		client, server, roots := store.Get()
		Expect(client).To(Equal(newClient))
		Expect(server).To(Equal(newServer))
		Expect(roots).To(BeIdenticalTo(newRoots))
	})

	Context("when the TSA becomes unavailable after startup", func() {
		BeforeEach(func() {
			tsaClient.GetMTLSCertsReturns(tls.Certificate{}, tls.Certificate{}, nil, errors.New("unavailable"))
		})

		It("keeps the last credentials and retries every five minutes until refresh succeeds", func() {
			Eventually(process.Ready()).Should(BeClosed())
			expectRefreshAfter(interval)
			expectRefreshAfter(5 * time.Minute)
			client, server, roots := store.Get()
			Expect(client).To(Equal(oldClient))
			Expect(server).To(Equal(oldServer))
			Expect(roots).To(BeIdenticalTo(oldRoots))

			tsaClient.GetMTLSCertsReturns(newClient, newServer, newRoots, nil)
			expectRefreshAfter(5 * time.Minute)
			client, server, roots = store.Get()
			Expect(client).To(Equal(newClient))
			Expect(server).To(Equal(newServer))
			Expect(roots).To(BeIdenticalTo(newRoots))
			expectRefreshAfter(interval)
		})

		It("stops while waiting to retry a failed refresh", func() {
			Eventually(process.Ready()).Should(BeClosed())
			expectRefreshAfter(interval)
			// AfterEach signals the runner and verifies the timer is stopped.
		})
	})

	Context("when interrupted during the initial request", func() {
		BeforeEach(func() {
			tsaClient.GetMTLSCertsCalls(func(ctx context.Context) (tls.Certificate, tls.Certificate, *x509.CertPool, error) {
				<-ctx.Done()
				return tls.Certificate{}, tls.Certificate{}, nil, ctx.Err()
			})
		})

		It("cancels the request without becoming ready", func() {
			Eventually(tsaClient.GetMTLSCertsCallCount).Should(Equal(1))
			process.Signal(os.Interrupt)
			Eventually(process.Wait(), time.Second).Should(Receive(BeNil()))
			Expect(process.Ready()).NotTo(BeClosed())
		})
	})

	Context("when interrupted during a refresh", func() {
		BeforeEach(func() {
			tsaClient.GetMTLSCertsCalls(func(ctx context.Context) (tls.Certificate, tls.Certificate, *x509.CertPool, error) {
				if tsaClient.GetMTLSCertsCallCount() == 1 {
					return oldClient, oldServer, oldRoots, nil
				}
				<-ctx.Done()
				return tls.Certificate{}, tls.Certificate{}, nil, ctx.Err()
			})
		})

		It("cancels the request and stops refreshing", func() {
			Eventually(process.Ready()).Should(BeClosed())
			clock.Increment(interval)
			Eventually(tsaClient.GetMTLSCertsCallCount).Should(Equal(2))
			process.Signal(os.Interrupt)
			Eventually(process.Wait(), time.Second).Should(Receive(BeNil()))
			clock.Increment(2 * interval)
			Expect(tsaClient.GetMTLSCertsCallCount()).To(Equal(2))
		})
	})
})
