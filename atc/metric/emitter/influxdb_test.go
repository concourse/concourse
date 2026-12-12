package emitter_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	"code.cloudfoundry.org/lager/v3"
	"github.com/concourse/concourse/v8/atc/metric"
	"github.com/concourse/concourse/v8/atc/metric/emitter"
	"github.com/concourse/concourse/v8/atc/metric/emitter/emitterfakes"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/influxdata/influxdb-client-go/v2/api/write"
)

type fakeWriteAPIBlocking struct {
	mutex   sync.Mutex
	points  []*write.Point
	flushes int
}

func (f *fakeWriteAPIBlocking) WriteRecord(_ context.Context, _ ...string) error {
	return nil
}

func (f *fakeWriteAPIBlocking) WritePoint(_ context.Context, points ...*write.Point) error {
	f.mutex.Lock()
	defer f.mutex.Unlock()
	f.points = append(f.points, points...)
	return nil
}

func (f *fakeWriteAPIBlocking) EnableBatching() {}

func (f *fakeWriteAPIBlocking) Flush(_ context.Context) error {
	f.mutex.Lock()
	defer f.mutex.Unlock()
	f.flushes++
	return nil
}

func (f *fakeWriteAPIBlocking) pointAt(index int) string {
	f.mutex.Lock()
	defer f.mutex.Unlock()
	if index >= len(f.points) {
		return ""
	}
	return strings.TrimSpace(write.PointToLineProtocol(f.points[index], time.Nanosecond))
}

func (f *fakeWriteAPIBlocking) flushCount() int {
	f.mutex.Lock()
	defer f.mutex.Unlock()
	return f.flushes
}

var _ = Describe("InfluxDBEmitter", func() {
	var (
		influxDBEmitter *emitter.InfluxDBEmitter
		influxDBClient  *emitterfakes.FakeInfluxDBClient
		influxWriteAPI  *fakeWriteAPIBlocking
		testLogger      lager.Logger
	)

	BeforeEach(func() {
		testLogger = lager.NewLogger("test")

		influxWriteAPI = &fakeWriteAPIBlocking{}
		influxDBClient = &emitterfakes.FakeInfluxDBClient{}
		influxDBClient.WriteAPIBlockingReturns(influxWriteAPI)
	})

	Context("Emit", func() {
		Context("with batch size 2", func() {
			BeforeEach(func() {
				influxDBEmitter = &emitter.InfluxDBEmitter{
					Client:        influxDBClient,
					Org:           "test-org",
					Bucket:        "test-bucket",
					BatchSize:     2,
					BatchDuration: 300 * time.Second,
				}
			})

			AfterEach(func() {
				influxDBEmitter.SubmitBatch(testLogger)
			})

			It("should write no batches to InfluxDB", func() {
				influxDBEmitter.Emit(testLogger, metric.Event{})
				Eventually(influxWriteAPI.flushCount).Should(BeNumerically("==", 0))
			})

			It("should write 1 batch to InfluxDB", func() {
				for range 3 {
					influxDBEmitter.Emit(testLogger, metric.Event{})
				}
				Eventually(influxWriteAPI.flushCount).Should(BeNumerically("==", 1))
			})

			It("should write 2 batches to InfluxDB", func() {
				for range 4 {
					influxDBEmitter.Emit(testLogger, metric.Event{})
				}
				Eventually(influxWriteAPI.flushCount).Should(BeNumerically("==", 2))
			})

			It("should write points to the configured org and bucket", func() {
				influxDBEmitter.Emit(testLogger, metric.Event{})
				influxDBEmitter.SubmitBatch(testLogger)
				Eventually(influxDBClient.WriteAPIBlockingCallCount).Should(BeNumerically("==", 1))
				org, bucket := influxDBClient.WriteAPIBlockingArgsForCall(0)
				Expect(org).To(Equal("test-org"))
				Expect(bucket).To(Equal("test-bucket"))
			})

			It("should populate the batch points", func() {
				influxDBEmitter.Emit(testLogger, metric.Event{
					Name:  "build started",
					Value: 123,
					Attributes: map[string]string{
						"pipeline":   "test1",
						"job":        "job1",
						"build_name": "build1",
						"build_id":   "123",
						"team_name":  "team1",
					},
					Host: "localhost",
				})
				influxDBEmitter.Emit(testLogger, metric.Event{
					Name:  "build finished",
					Value: 100,
					Attributes: map[string]string{
						"pipeline":     "test2",
						"job":          "job2",
						"build_name":   "build2",
						"build_id":     "456",
						"build_status": "succeeded",
						"team_name":    "team2",
					},
					Host: "localhost",
				})

				Eventually(func() string {
					return influxWriteAPI.pointAt(0)
				}).Should(Equal(`build\ started,build_id=123,build_name=build1,host=localhost,job=job1,pipeline=test1,team_name=team1 value=123`))

				Eventually(func() string {
					return influxWriteAPI.pointAt(1)
				}).Should(Equal(`build\ finished,build_id=456,build_name=build2,build_status=succeeded,host=localhost,job=job2,pipeline=test2,team_name=team2 value=100`))
			})
		})

		Context("with batch duration 1 nanosecond", func() {
			BeforeEach(func() {
				influxDBEmitter = &emitter.InfluxDBEmitter{
					Client:        influxDBClient,
					BatchSize:     5000,
					BatchDuration: 1 * time.Nanosecond,
				}
			})

			AfterEach(func() {
				influxDBEmitter.SubmitBatch(testLogger)
			})

			It("should write no batches to InfluxDB", func() {
				Eventually(influxWriteAPI.flushCount).Should(BeNumerically("==", 0))
			})

			It("should write 1 batch to InfluxDB", func() {
				influxDBEmitter.Emit(testLogger, metric.Event{})
				time.Sleep(2 * time.Nanosecond)
				Eventually(influxWriteAPI.flushCount).Should(BeNumerically("==", 1))
			})

			It("should write 2 batches to InfluxDB", func() {
				for range 2 {
					influxDBEmitter.Emit(testLogger, metric.Event{})
					time.Sleep(2 * time.Nanosecond)
				}
				Eventually(influxWriteAPI.flushCount).Should(BeNumerically("==", 2))
			})
		})
	})

	Context("NewEmitter", func() {
		It("authenticates with the configured token and writes to the configured org and bucket", func() {
			requests := make(chan *http.Request, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests <- r
				w.WriteHeader(http.StatusNoContent)
			}))
			defer server.Close()

			config := &emitter.InfluxDBConfig{
				URL:           server.URL,
				Org:           "test-org",
				Bucket:        "test-bucket",
				AccessToken:   "test-token",
				BatchSize:     1,
				BatchDuration: 30 * time.Second,
			}

			metricEmitter, err := config.NewEmitter(nil)
			Expect(err).ToNot(HaveOccurred())

			metricEmitter.Emit(testLogger, metric.Event{
				Name:       "build started",
				Value:      123,
				Attributes: map[string]string{"pipeline": "test1"},
				Host:       "localhost",
			})

			var request *http.Request
			Eventually(requests).Should(Receive(&request))
			Expect(request.URL.Path).To(Equal("/api/v2/write"))
			Expect(request.URL.Query().Get("org")).To(Equal("test-org"))
			Expect(request.URL.Query().Get("bucket")).To(Equal("test-bucket"))
			Expect(request.Header.Get("Authorization")).To(Equal("Token test-token"))
		})
	})
})
