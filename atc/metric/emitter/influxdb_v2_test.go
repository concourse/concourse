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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/influxdata/influxdb-client-go/v2/api"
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

type fakeInfluxDBV2Client struct {
	mutex  sync.Mutex
	api    api.WriteAPIBlocking
	orgs   []string
	bucket []string
}

func (c *fakeInfluxDBV2Client) WriteAPIBlocking(org, bucket string) api.WriteAPIBlocking {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.orgs = append(c.orgs, org)
	c.bucket = append(c.bucket, bucket)
	return c.api
}

func (c *fakeInfluxDBV2Client) Close() {}

var _ = Describe("InfluxDBV2Emitter", func() {
	var (
		v2Emitter  *emitter.InfluxDBV2Emitter
		v2Client   *fakeInfluxDBV2Client
		writeAPI   *fakeWriteAPIBlocking
		testLogger lager.Logger
	)

	BeforeEach(func() {
		testLogger = lager.NewLogger("test")
		writeAPI = &fakeWriteAPIBlocking{}
		v2Client = &fakeInfluxDBV2Client{api: writeAPI}
	})

	Context("Emit", func() {
		BeforeEach(func() {
			v2Emitter = &emitter.InfluxDBV2Emitter{
				Client:        v2Client,
				Org:           "test-org",
				Bucket:        "test-bucket",
				BatchSize:     2,
				BatchDuration: 300 * time.Second,
			}
		})

		It("writes batched points to the configured org and bucket", func() {
			v2Emitter.Emit(testLogger, metric.Event{
				Name:       "build started",
				Value:      123,
				Attributes: map[string]string{"pipeline": "test1"},
				Host:       "localhost",
			})
			Eventually(writeAPI.flushCount).Should(Equal(0))

			v2Emitter.Emit(testLogger, metric.Event{
				Name:       "build finished",
				Value:      100,
				Attributes: map[string]string{"pipeline": "test2"},
				Host:       "localhost",
			})
			Eventually(writeAPI.flushCount).Should(Equal(1))
			Eventually(func() string { return writeAPI.pointAt(0) }).Should(Equal(`build\ started,host=localhost,pipeline=test1 value=123`))
			Eventually(func() string { return writeAPI.pointAt(1) }).Should(Equal(`build\ finished,host=localhost,pipeline=test2 value=100`))

			v2Client.mutex.Lock()
			defer v2Client.mutex.Unlock()
			Expect(v2Client.orgs).To(Equal([]string{"test-org"}))
			Expect(v2Client.bucket).To(Equal([]string{"test-bucket"}))
		})
	})

	Context("InfluxDBConfig.NewEmitter", func() {
		It("uses the v2 client with token auth when v2 fields are configured", func() {
			requests := make(chan *http.Request, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests <- r
				w.WriteHeader(http.StatusNoContent)
			}))
			defer server.Close()

			cfg := &emitter.InfluxDBConfig{
				URL:           server.URL,
				Org:           "test-org",
				Bucket:        "test-bucket",
				AccessToken:   "test-token",
				BatchSize:     1,
				BatchDuration: 30 * time.Second,
			}

			metricEmitter, err := cfg.NewEmitter(nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(metricEmitter).To(BeAssignableToTypeOf(&emitter.InfluxDBV2Emitter{}))

			metricEmitter.Emit(testLogger, metric.Event{
				Name:       "build started",
				Value:      123,
				Attributes: map[string]string{"pipeline": "test1"},
				Host:       "localhost",
			})

			var req *http.Request
			Eventually(requests).Should(Receive(&req))
			Expect(req.URL.Path).To(Equal("/api/v2/write"))
			Expect(req.URL.Query().Get("org")).To(Equal("test-org"))
			Expect(req.URL.Query().Get("bucket")).To(Equal("test-bucket"))
			Expect(req.Header.Get("Authorization")).To(Equal("Token test-token"))
		})

		It("keeps the v1 emitter when only v1 fields are configured", func() {
			cfg := &emitter.InfluxDBConfig{
				URL:           "http://localhost:8086",
				Database:      "concourse",
				Username:      "user",
				Password:      "pass",
				BatchSize:     5000,
				BatchDuration: 300 * time.Second,
			}

			metricEmitter, err := cfg.NewEmitter(nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(metricEmitter).To(BeAssignableToTypeOf(&emitter.InfluxDBEmitter{}))
		})
	})
})
