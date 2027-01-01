package worker_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"os"
	"time"

	"code.cloudfoundry.org/lager/v3/lagertest"
	"github.com/concourse/concourse/v8/mtls"
	"github.com/concourse/concourse/v8/worker"
	"github.com/concourse/concourse/v8/worker/workerfakes"
	"github.com/tedsuo/ifrit"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("MTLS Runner", func() {
	var (
		tsaClient *workerfakes.FakeTSAClient
		store     *mtls.CertStore
		interval  time.Duration
		process   ifrit.Process

		oldClient = tls.Certificate{Certificate: [][]byte{[]byte("old client")}}
		oldServer = tls.Certificate{Certificate: [][]byte{[]byte("old server")}}
		oldRoots  = x509.NewCertPool()
		newClient = tls.Certificate{Certificate: [][]byte{[]byte("new client")}}
		newServer = tls.Certificate{Certificate: [][]byte{[]byte("new server")}}
		newRoots  = x509.NewCertPool()
	)

	BeforeEach(func() {
		interval = 50 * time.Millisecond
		store = mtls.NewCertStore()
		tsaClient = new(workerfakes.FakeTSAClient)
		tsaClient.GetMTLSCertsReturnsOnCall(0, oldClient, oldServer, oldRoots, nil)
		tsaClient.GetMTLSCertsReturns(newClient, newServer, newRoots, nil)
	})

	JustBeforeEach(func() {
		logger := lagertest.NewTestLogger("mtls-runner")
		process = ifrit.Background(worker.NewMTLSRunner(logger, interval, tsaClient, store))
	})

	AfterEach(func() {
		process.Signal(os.Interrupt)
		Eventually(process.Wait(), time.Second).Should(Receive(BeNil()))
	})

	Context("before the first tick", func() {
		BeforeEach(func() {
			interval = 12 * time.Hour
		})

		It("publishes both identities and the trusted roots before becoming ready", func() {
			Eventually(process.Ready()).Should(BeClosed())
			Expect(tsaClient.GetMTLSCertsCallCount()).To(Equal(1))
			client, server, roots := store.Get()
			Expect(client).To(Equal(oldClient))
			Expect(server).To(Equal(oldServer))
			Expect(roots).To(BeIdenticalTo(oldRoots))
		})
	})

	Context("when the first certificate request fails", func() {
		BeforeEach(func() {
			interval = 12 * time.Hour
			tsaClient.GetMTLSCertsReturnsOnCall(0, tls.Certificate{}, tls.Certificate{}, nil, errors.New("unavailable"))
		})

		It("waits for a successful retry before becoming ready", func() {
			Eventually(tsaClient.GetMTLSCertsCallCount).Should(Equal(1))
			Consistently(process.Ready()).ShouldNot(BeClosed())

			Eventually(process.Ready(), 10*time.Second).Should(BeClosed())
			Expect(tsaClient.GetMTLSCertsCallCount()).To(Equal(2))
			client, server, roots := store.Get()
			Expect(client).To(Equal(newClient))
			Expect(server).To(Equal(newServer))
			Expect(roots).To(BeIdenticalTo(newRoots))
		})
	})

	It("replaces both identities and the trusted roots and keeps refreshing", func() {
		Eventually(tsaClient.GetMTLSCertsCallCount).Should(BeNumerically(">=", 3))
		client, server, roots := store.Get()
		Expect(client).To(Equal(newClient))
		Expect(server).To(Equal(newServer))
		Expect(roots).To(BeIdenticalTo(newRoots))
	})

	Context("when the TSA becomes unavailable after startup", func() {
		BeforeEach(func() {
			tsaClient.GetMTLSCertsReturns(tls.Certificate{}, tls.Certificate{}, nil, errors.New("unavailable"))
		})

		It("keeps the last credentials until a refresh succeeds", func() {
			Eventually(tsaClient.GetMTLSCertsCallCount).Should(BeNumerically(">=", 2))
			client, server, roots := store.Get()
			Expect(client).To(Equal(oldClient))
			Expect(server).To(Equal(oldServer))
			Expect(roots).To(BeIdenticalTo(oldRoots))

			tsaClient.GetMTLSCertsReturns(newClient, newServer, newRoots, nil)
			Eventually(func(g Gomega) {
				client, server, roots := store.Get()
				g.Expect(client).To(Equal(newClient))
				g.Expect(server).To(Equal(newServer))
				g.Expect(roots).To(BeIdenticalTo(newRoots))
			}).Should(Succeed())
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
			Eventually(tsaClient.GetMTLSCertsCallCount).Should(Equal(2))
			process.Signal(os.Interrupt)
			Eventually(process.Wait(), time.Second).Should(Receive(BeNil()))
			Consistently(tsaClient.GetMTLSCertsCallCount, 2*interval).Should(Equal(2))
		})
	})
})
