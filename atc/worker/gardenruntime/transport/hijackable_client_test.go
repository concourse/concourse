package transport_test

import (
	"errors"
	"net/http"
	"net/url"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/concourse/concourse/v8/atc/db"
	"github.com/concourse/concourse/v8/atc/db/dbfakes"
	"github.com/concourse/concourse/v8/atc/worker/gardenruntime/transport"
	"github.com/concourse/concourse/v8/atc/worker/gardenruntime/transport/transportfakes"
	"github.com/concourse/retryhttp"
	"github.com/concourse/retryhttp/retryhttpfakes"
)

var _ = Describe("HijackableClient #Do", func() {
	var (
		request              http.Request
		fakeDB               *transportfakes.FakeTransportDB
		savedWorker          *dbfakes.FakeWorker
		savedWorkerAddress   string
		fakeHijackableClient *retryhttpfakes.FakeHijackableClient
		secure               *retryhttpfakes.FakeHijackableClient
		hijackableClient     retryhttp.HijackableClient
		response             *http.Response
		err                  error
		fakeHijackCloser     *retryhttpfakes.FakeHijackCloser
		actualHijackCloser   retryhttp.HijackCloser
	)

	BeforeEach(func() {
		fakeDB = new(transportfakes.FakeTransportDB)
		fakeHijackableClient = new(retryhttpfakes.FakeHijackableClient)
		secure = new(retryhttpfakes.FakeHijackableClient)
		fakeHijackCloser = new(retryhttpfakes.FakeHijackCloser)
		worker := new(dbfakes.FakeWorker)
		worker.NameReturns("some-worker")
		endpoint := transport.NewGardenEndpoint(worker, fakeDB)
		hijackableClient = transport.NewHijackableClient(endpoint, fakeHijackableClient, secure)
		requestUrl, err := url.Parse("https://1.2.3.4/something")
		Expect(err).NotTo(HaveOccurred())

		request = http.Request{
			URL: requestUrl,
		}

		savedWorkerAddress = "some-garden-addr"
		savedWorker = new(dbfakes.FakeWorker)
		savedWorker.GardenAddrReturns(&savedWorkerAddress)
		savedWorker.ExpiresAtReturns(time.Now().Add(123 * time.Minute))
		savedWorker.StateReturns(db.WorkerStateRunning)

		fakeDB.GetWorkerReturns(savedWorker, true, nil)

		fakeHijackableClient.DoReturns(&http.Response{StatusCode: http.StatusTeapot}, fakeHijackCloser, nil)
	})

	JustBeforeEach(func() {
		response, actualHijackCloser, err = hijackableClient.Do(&request)
	})

	It("returns the response", func() {
		Expect(err).NotTo(HaveOccurred())
		Expect(actualHijackCloser).To(Equal(fakeHijackCloser))
		Expect(response).To(Equal(&http.Response{StatusCode: http.StatusTeapot}))
	})

	It("sends the request with worker's garden address", func() {
		Expect(fakeHijackableClient.DoCallCount()).To(Equal(1))
		actualRequest := fakeHijackableClient.DoArgsForCall(0)
		Expect(actualRequest.URL.Host).To(Equal(*savedWorker.GardenAddr()))
		Expect(actualRequest.URL.Path).To(Equal("/something"))
		Expect(actualRequest.URL.Scheme).To(Equal("http"))
	})

	Context("when the lookup of the worker in the db errors", func() {
		var expectedErr error
		BeforeEach(func() {
			expectedErr = errors.New("some-db-error")
			fakeDB.GetWorkerReturns(nil, true, expectedErr)
		})

		It("throws an error", func() {
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(expectedErr.Error()))
		})
	})

	Context("when the worker is not found in the db", func() {
		BeforeEach(func() {
			fakeDB.GetWorkerReturns(nil, false, nil)
		})

		It("throws an error", func() {
			Expect(err).To(HaveOccurred())
			Expect(err).To(Equal(transport.WorkerMissingError{WorkerName: "some-worker"}))
		})
	})

	Context("when the worker is stalled in the db", func() {
		BeforeEach(func() {
			stalledWorker := new(dbfakes.FakeWorker)
			stalledWorker.StateReturns(db.WorkerStateStalled)
			fakeDB.GetWorkerReturns(stalledWorker, true, nil)
		})

		It("throws a descriptive error", func() {
			Expect(err).To(HaveOccurred())
			Expect(err).To(Equal(transport.WorkerUnreachableError{
				WorkerName:  "some-worker",
				WorkerState: "stalled",
			}))
		})
	})

	It("reuses the request cached host on subsequent calls", func() {
		Expect(fakeDB.GetWorkerCallCount()).To(Equal(1))
		_, _, err := hijackableClient.Do(&request)
		Expect(err).NotTo(HaveOccurred())
		Expect(fakeDB.GetWorkerCallCount()).To(Equal(1))
	})

	Context("when inner Do fails", func() {
		BeforeEach(func() {
			fakeHijackableClient.DoReturns(nil, nil, errors.New("some-error"))
		})

		It("reconnects over HTTPS after the worker address changes", func() {
			newAddr := "new-worker:7777"
			savedWorker.GardenAddrReturns(&newAddr)
			savedWorker.GardenMTLSSupportedReturns(true)
			secure.DoReturns(&http.Response{StatusCode: http.StatusOK}, fakeHijackCloser, nil)
			Expect(fakeDB.GetWorkerCallCount()).To(Equal(1))
			_, _, err := hijackableClient.Do(&request)
			Expect(err).NotTo(HaveOccurred())
			Expect(fakeDB.GetWorkerCallCount()).To(Equal(2))
			Expect(secure.DoArgsForCall(0).URL.String()).To(Equal("https://new-worker:7777/something"))
		})
	})
})
