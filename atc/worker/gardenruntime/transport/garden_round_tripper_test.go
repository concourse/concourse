package transport_test

import (
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/concourse/concourse/v8/atc/db/dbfakes"
	"github.com/concourse/concourse/v8/atc/worker/gardenruntime/transport"
	"github.com/concourse/concourse/v8/atc/worker/gardenruntime/transport/transportfakes"
	"github.com/concourse/retryhttp/retryhttpfakes"

	"github.com/concourse/concourse/v8/atc/db"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("GardenRoundTripper #RoundTrip", func() {
	var (
		request          http.Request
		endpoint         *transport.GardenEndpoint
		fakeDB           *transportfakes.FakeTransportDB
		fakeRoundTripper *retryhttpfakes.FakeRoundTripper
		plain            *retryhttpfakes.FakeRoundTripper
		roundTripper     http.RoundTripper
		response         *http.Response
		err              error
	)

	BeforeEach(func() {
		fakeDB = new(transportfakes.FakeTransportDB)
		fakeRoundTripper = new(retryhttpfakes.FakeRoundTripper)
		plain = new(retryhttpfakes.FakeRoundTripper)
		plain.RoundTripReturns(&http.Response{StatusCode: http.StatusOK}, nil)
		workerAddr := "some-worker-address"
		worker := new(dbfakes.FakeWorker)
		worker.NameReturns("some-worker")
		worker.GardenAddrReturns(&workerAddr)
		worker.GardenMTLSSupportedReturns(true)
		endpoint = transport.NewGardenEndpoint(worker, fakeDB)
		roundTripper = transport.NewGardenRoundTripper(endpoint, plain, fakeRoundTripper)
		requestUrl, err := url.Parse("https://1.2.3.4/something")
		Expect(err).NotTo(HaveOccurred())

		request = http.Request{
			URL: requestUrl,
		}

		fakeRoundTripper.RoundTripReturns(&http.Response{StatusCode: http.StatusTeapot}, nil)
	})

	JustBeforeEach(func() {
		response, err = roundTripper.RoundTrip(&request)
	})

	It("returns the response", func() {
		Expect(err).NotTo(HaveOccurred())
		Expect(response).To(Equal(&http.Response{StatusCode: http.StatusTeapot}))
	})

	It("sends the request with worker's garden address", func() {
		Expect(fakeRoundTripper.RoundTripCallCount()).To(Equal(1))
		actualRequest := fakeRoundTripper.RoundTripArgsForCall(0)
		Expect(actualRequest.URL.Host).To(Equal("some-worker-address"))
		Expect(actualRequest.URL.Path).To(Equal("/something"))
		Expect(actualRequest.URL.Scheme).To(Equal("https"))
	})

	It("reuses the request cached host on subsequent calls", func() {
		Expect(fakeDB.GetWorkerCallCount()).To(Equal(0))
		_, err := roundTripper.RoundTrip(&request)
		Expect(err).NotTo(HaveOccurred())
		Expect(fakeDB.GetWorkerCallCount()).To(Equal(0))
	})

	Context("when inner roundtrip fails", func() {
		BeforeEach(func() {
			fakeRoundTripper.RoundTripReturns(nil, errors.New("some-error"))

			address := "some-new-worker-address"
			savedWorker := new(dbfakes.FakeWorker)
			savedWorker.GardenAddrReturns(&address)
			savedWorker.ExpiresAtReturns(time.Now().Add(123 * time.Minute))
			savedWorker.StateReturns(db.WorkerStateRunning)

			fakeDB.GetWorkerReturns(savedWorker, true, nil)
		})

		It("updates cached request host on subsequent call", func() {
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("some-error"))

			Expect(fakeRoundTripper.RoundTripCallCount()).To(Equal(1))
			actualRequest := fakeRoundTripper.RoundTripArgsForCall(0)
			Expect(actualRequest.URL.Host).To(Equal("some-worker-address"))
			Expect(fakeDB.GetWorkerCallCount()).To(Equal(0))

			_, err := roundTripper.RoundTrip(&request)
			Expect(err).NotTo(HaveOccurred())

			Expect(fakeDB.GetWorkerCallCount()).To(Equal(1))
			Expect(fakeRoundTripper.RoundTripCallCount()).To(Equal(1))
			actualRequest = plain.RoundTripArgsForCall(0)
			Expect(actualRequest.URL.Scheme).To(Equal("http"))
			Expect(actualRequest.URL.Host).To(Equal("some-new-worker-address"))
		})

		It("refreshes the address and protocol for process streams and subsequent requests", func() {
			Expect(err).To(HaveOccurred())
			hijacker := new(retryhttpfakes.FakeHijackableClient)
			hijacker.DoReturns(&http.Response{StatusCode: http.StatusSwitchingProtocols}, nil, nil)
			client := transport.NewHijackableClient(endpoint, hijacker, nil)
			_, _, err := client.Do(&request)
			Expect(err).NotTo(HaveOccurred())
			stream := hijacker.DoArgsForCall(0)
			Expect(stream.URL.String()).To(Equal("http://some-new-worker-address/something"))
			Expect(stream.Host).To(Equal("some-new-worker-address"))

			_, err = roundTripper.RoundTrip(&request)
			Expect(err).NotTo(HaveOccurred())
			Expect(plain.RoundTripArgsForCall(0).URL).To(Equal(stream.URL))
			Expect(fakeDB.GetWorkerCallCount()).To(Equal(1))
		})

		Context("when the lookup of the worker in the db errors", func() {
			var expectedErr error
			BeforeEach(func() {
				expectedErr = errors.New("some-db-error")
				fakeDB.GetWorkerReturns(nil, true, expectedErr)
			})

			It("throws an error", func() {
				_, err := roundTripper.RoundTrip(&request)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring(expectedErr.Error()))
			})
		})

		Context("when the worker is in the DB and the garden addr is empty", func() {
			BeforeEach(func() {
				runningWorker := new(dbfakes.FakeWorker)
				runningWorker.StateReturns(db.WorkerStateStalled)
				runningWorker.GardenAddrReturns(nil)

				fakeDB.GetWorkerReturns(runningWorker, true, nil)
			})

			It("throws a descriptive error", func() {
				_, err := roundTripper.RoundTrip(&request)
				Expect(err).To(MatchError("worker 'some-worker' is unreachable (state is 'stalled')"))
			})
		})

		Context("when the worker is not found in the db", func() {
			BeforeEach(func() {
				fakeDB.GetWorkerReturns(nil, false, nil)
			})

			It("throws an error", func() {
				_, err := roundTripper.RoundTrip(&request)
				Expect(err).To(HaveOccurred())
				Expect(err).To(Equal(transport.WorkerMissingError{WorkerName: "some-worker"}))
			})
		})
	})
})
