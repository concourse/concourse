package tsacmd

import (
	"bytes"
	"context"
	"crypto/x509"
	"io"
	"net/http"
	"testing"
	"time"

	"code.cloudfoundry.org/clock/fakeclock"
	"code.cloudfoundry.org/lager/v3/lagertest"
	"github.com/concourse/concourse/v8/flag"
	"github.com/concourse/concourse/v8/mtls"
	"github.com/concourse/concourse/v8/tsa"
	"github.com/concourse/retryhttp/retryhttpfakes"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestCmd(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "TSA Cmd Suite")
}

var _ = Describe("TSA mTLS certificate refresh", func() {
	var (
		fakeClock *fakeclock.FakeClock
		transport *retryhttpfakes.FakeRoundTripper
		ready     chan struct{}
	)

	BeforeEach(func() {
		now := time.Now()
		fakeClock = fakeclock.NewFakeClock(now)
		client, srv, ca, err := mtls.GenerateServerAndClientCerts(now.Add(-time.Minute), now.Add(24*time.Hour))
		Expect(err).NotTo(HaveOccurred())
		certs, err := mtls.MarshalCertsWithCAs(client, srv, []*x509.Certificate{ca})
		Expect(err).NotTo(HaveOccurred())

		var endpoint flag.URL
		Expect(endpoint.UnmarshalFlag("http://atc")).To(Succeed())
		transport = new(retryhttpfakes.FakeRoundTripper)
		transport.RoundTripReturns(&http.Response{
			StatusCode: http.StatusServiceUnavailable,
			Body:       http.NoBody,
		}, nil)
		transport.RoundTripReturnsOnCall(1, &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(bytes.NewReader(certs)),
		}, nil)

		s := &server{
			logger:            lagertest.NewTestLogger("tsa"),
			atcEndpointPicker: tsa.NewRandomATCEndpointPicker([]flag.URL{endpoint}),
			httpClient:        &http.Client{Transport: transport},
		}

		ctx, cancel := context.WithCancel(context.Background())
		ready = make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.refreshMTLSCerts(ctx, ready, fakeClock)
		}()
		DeferCleanup(func() {
			cancel()
			Eventually(done).Should(BeClosed())
			Expect(fakeClock.WatcherCount()).To(BeZero())
		})
		Eventually(fakeClock.WatcherCount).Should(Equal(1))
	})

	expectFetchAfter := func(delay time.Duration) {
		GinkgoHelper()
		calls := transport.RoundTripCallCount()
		fakeClock.Increment(delay - time.Nanosecond)
		Expect(fakeClock.WatcherCount()).To(Equal(1))
		Expect(transport.RoundTripCallCount()).To(Equal(calls))

		fakeClock.Increment(time.Nanosecond)
		Eventually(fakeClock.WatcherCount).Should(Equal(1))
		Expect(transport.RoundTripCallCount()).To(Equal(calls + 1))
		Expect(ready).To(BeClosed())
	}

	It("retries after five seconds at startup and five minutes after readiness", func() {
		Expect(transport.RoundTripCallCount()).To(Equal(1))
		Expect(ready).NotTo(BeClosed())

		expectFetchAfter(5 * time.Second)
		expectFetchAfter(12 * time.Hour)
		expectFetchAfter(5 * time.Minute)
	})
})
