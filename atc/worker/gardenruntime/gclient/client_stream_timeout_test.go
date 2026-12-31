package gclient_test

import (
	"context"
	"net/http"
	"time"

	"code.cloudfoundry.org/garden"
	"code.cloudfoundry.org/lager/v3"
	"github.com/concourse/concourse/v8/atc/db/dbfakes"
	"github.com/concourse/concourse/v8/atc/worker/gardenruntime/gclient"
	"github.com/concourse/concourse/v8/atc/worker/gardenruntime/transport/transportfakes"
	"github.com/concourse/concourse/v8/mtls"
	"github.com/concourse/retryhttp"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/ghttp"
)

var _ = Describe("stream http client", func() {
	var (
		gServer    *ghttp.Server
		store      *mtls.CertStore
		ctx        context.Context
		cancelFunc context.CancelFunc
	)

	BeforeEach(func() {
		store = newCertStore()
		gServer = ghttp.NewUnstartedServer()
		gServer.HTTPTestServer.TLS = mtls.NewServerTLSConfig(store, 0)
		gServer.HTTPTestServer.StartTLS()
		ctx, cancelFunc = context.WithCancel(context.Background())
	})

	AfterEach(func() {
		cancelFunc()
		gServer.Close()
	})

	Context("blocking forever", func() {
		BeforeEach(func() {
			gServer.Reset()
			gServer.AppendHandlers(func(w http.ResponseWriter, r *http.Request) {
				<-ctx.Done()
			})
		})

		It("fails once context expires", func() {
			fakeTransport := new(transportfakes.FakeTransportDB)
			fakeLogger := lager.NewLogger("test")
			hostname := gServer.Addr()
			worker := new(dbfakes.FakeWorker)
			worker.NameReturns("wont-talk-to-you")
			worker.GardenAddrReturns(&hostname)
			worker.GardenMTLSSupportedReturns(true)

			clientFactory := gclient.NewGardenClientFactory(
				fakeTransport,
				fakeLogger,
				worker,
				retryhttp.NewExponentialBackOffFactory(1*time.Second),
				1*time.Second,
				store,
			)

			client := clientFactory.NewClient()
			_, err := client.Create(garden.ContainerSpec{})
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(Or(
				ContainSubstring("Client.Timeout"),
				ContainSubstring("context deadline exceeded"),
			))
		})
	})
})
