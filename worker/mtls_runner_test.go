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
		store.Set(oldClient, oldServer, oldRoots)
		tsaClient = new(workerfakes.FakeTSAClient)
		tsaClient.GetMTLSCertsReturns(newClient, newServer, newRoots, nil)
	})

	JustBeforeEach(func() {
		logger := lagertest.NewTestLogger("mtls-runner")
		process = ifrit.Background(worker.NewMTLSRunner(logger, interval, tsaClient, store))
		Eventually(process.Ready()).Should(BeClosed())
	})

	AfterEach(func() {
		process.Signal(os.Interrupt)
		Eventually(process.Wait()).Should(Receive(BeNil()))
	})

	Context("before the first tick", func() {
		BeforeEach(func() {
			interval = 12 * time.Hour
		})

		It("becomes ready without fetching the startup credentials again", func() {
			Consistently(tsaClient.GetMTLSCertsCallCount).Should(BeZero())
		})
	})

	It("replaces both identities and the trusted roots and keeps refreshing", func() {
		Eventually(tsaClient.GetMTLSCertsCallCount).Should(BeNumerically(">=", 2))
		client, server, roots := store.Get()
		Expect(client).To(Equal(newClient))
		Expect(server).To(Equal(newServer))
		Expect(roots).To(BeIdenticalTo(newRoots))
	})

	Context("when the TSA is unavailable", func() {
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

	Context("when interrupted during a refresh", func() {
		BeforeEach(func() {
			tsaClient.GetMTLSCertsCalls(func(ctx context.Context) (tls.Certificate, tls.Certificate, *x509.CertPool, error) {
				<-ctx.Done()
				return tls.Certificate{}, tls.Certificate{}, nil, ctx.Err()
			})
		})

		It("cancels the request and stops refreshing", func() {
			Eventually(tsaClient.GetMTLSCertsCallCount).Should(Equal(1))
			process.Signal(os.Interrupt)
			Eventually(process.Wait()).Should(Receive(BeNil()))
			Consistently(tsaClient.GetMTLSCertsCallCount, 2*interval).Should(Equal(1))
		})
	})
})
