package worker_test

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"os"
	"time"

	"code.cloudfoundry.org/lager/v3/lagertest"
	"github.com/concourse/concourse/v8/atc/worker/gardenruntime/gclient"
	"github.com/concourse/concourse/v8/worker"
	"github.com/concourse/concourse/v8/worker/workerfakes"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/ghttp"
	"github.com/tedsuo/ifrit"
)

var _ = DescribeTable("Garden without Concourse mTLS", func(https, trustServer bool) {
	logger := lagertest.NewTestLogger("worker")
	store := newCertStore()
	baggageclaim := newMTLSServer(store)
	defer baggageclaim.Close()
	baggageclaim.AppendHandlers(ghttp.RespondWithJSONEncoded(http.StatusOK, []string{}))

	garden := ghttp.NewUnstartedServer()
	defer garden.Close()
	if https {
		garden.HTTPTestServer.StartTLS()
		if trustServer {
			// Simulate a trusted external CA without using the worker's cert store.
			roots := x509.NewCertPool()
			roots.AddCert(garden.HTTPTestServer.Certificate())
			original := http.DefaultTransport
			transport := original.(*http.Transport).Clone()
			transport.TLSClientConfig = &tls.Config{RootCAs: roots}
			http.DefaultTransport = transport
			defer func() {
				http.DefaultTransport = original
				transport.CloseIdleConnections()
			}()
		}
	} else {
		garden.HTTPTestServer.Start()
	}
	garden.RouteToHandler("GET", "/ping", ghttp.RespondWith(http.StatusOK, ""))
	garden.RouteToHandler("GET", "/containers", ghttp.RespondWithJSONEncoded(http.StatusOK, map[string][]string{"handles": {"test"}}))

	checker := worker.NewHealthChecker(logger, baggageclaim.URL(), garden.URL(), false, time.Second, store)
	recorder := httptest.NewRecorder()
	checker.CheckHealth(recorder, httptest.NewRequest("GET", "/", nil))
	body := parseHealthResponse(recorder.Result())
	Expect(body.Baggageclaim.Healthy).To(BeTrue())
	Expect(body.Garden.Healthy).To(Equal(trustServer))

	tsa := new(workerfakes.FakeTSAClient)
	client := gclient.BasicGardenClientWithRequestTimeout(logger, time.Second, garden.URL(), false, nil)
	process := ifrit.Invoke(worker.NewContainerSweeper(logger, 100*time.Millisecond, tsa, client, 1))
	defer func() {
		process.Signal(os.Interrupt)
		Eventually(process.Wait()).Should(Receive(BeNil()))
	}()
	Eventually(tsa.ContainersToDestroyCallCount, 5*time.Second).Should(BeNumerically(">", 0))
	if trustServer {
		_, handles := tsa.ReportContainersArgsForCall(0)
		Expect(handles).To(Equal([]string{"test"}))
	} else {
		Expect(body.Garden.ResponseError).To(ContainSubstring("x509"))
		Expect(tsa.ReportContainersCallCount()).To(BeZero())
		Expect(garden.ReceivedRequests()).To(BeEmpty())
	}
},
	Entry("HTTP", false, true),
	Entry("external HTTPS", true, true),
	Entry("untrusted external HTTPS", true, false),
)
