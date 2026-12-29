package emitter

import (
	"context"
	"crypto/tls"
	"fmt"
	"maps"
	"sync"
	"time"

	"code.cloudfoundry.org/lager/v3"
	"github.com/concourse/concourse/v8/atc/metric"

	influxclientv2 "github.com/influxdata/influxdb-client-go/v2"
	"github.com/influxdata/influxdb-client-go/v2/api"
)

// InfluxDBV2Client is a subset of influxdb-client-go/v2 Client for testability.
type InfluxDBV2Client interface {
	WriteAPIBlocking(org, bucket string) api.WriteAPIBlocking
	Close()
}

type InfluxDBV2Emitter struct {
	Client        InfluxDBV2Client
	Org           string
	Bucket        string
	BatchSize     int
	BatchDuration time.Duration

	mu            sync.Mutex
	batch         []metric.Event
	lastBatchTime time.Time
}

func newInfluxDBV2Emitter(config *InfluxDBConfig) metric.Emitter {
	opts := influxclientv2.DefaultOptions()
	opts.SetApplicationName("concourse")
	opts.SetBatchSize(uint(config.BatchSize))
	opts.SetFlushInterval(uint(config.BatchDuration / time.Millisecond))
	opts.SetMaxRetryTime(uint(time.Minute / time.Millisecond))
	if config.InsecureSkipVerify {
		opts.SetTLSConfig(&tls.Config{InsecureSkipVerify: true})
	}

	client := influxclientv2.NewClientWithOptions(config.URL, config.AccessToken, opts)
	return &InfluxDBV2Emitter{
		Client:        client,
		Org:           config.Org,
		Bucket:        config.Bucket,
		BatchSize:     int(config.BatchSize),
		BatchDuration: config.BatchDuration,
		batch:         make([]metric.Event, 0),
		lastBatchTime: time.Now(),
	}
}

func emitV2Batch(emitter *InfluxDBV2Emitter, logger lager.Logger, events []metric.Event) {
	logger.Debug("influxdb-emit-batch", lager.Data{
		"size": len(events),
	})

	writeAPI := emitter.Client.WriteAPIBlocking(emitter.Org, emitter.Bucket)
	writeAPI.EnableBatching()

	for _, event := range events {
		tags := map[string]string{
			"host": event.Host,
		}
		maps.Copy(tags, event.Attributes)

		point := influxclientv2.NewPoint(
			event.Name,
			tags,
			map[string]any{
				"value": event.Value,
			},
			event.Time,
		)
		writeAPI.WritePoint(context.Background(), point)
	}

	if err := writeAPI.Flush(context.Background()); err != nil {
		logger.Error("failed-to-send-points",
			fmt.Errorf("%w: %v", metric.ErrFailedToEmit, err))
		return
	}
}

func (emitter *InfluxDBV2Emitter) Emit(logger lager.Logger, event metric.Event) {
	emitter.mu.Lock()
	if emitter.lastBatchTime.IsZero() {
		emitter.lastBatchTime = time.Now()
	}
	emitter.batch = append(emitter.batch, event)
	duration := time.Since(emitter.lastBatchTime)
	shouldSubmit := len(emitter.batch) >= emitter.BatchSize || duration >= emitter.BatchDuration
	batchLen := len(emitter.batch)
	emitter.mu.Unlock()

	if shouldSubmit {
		logger.Debug("influxdb-pre-emit-batch", lager.Data{
			"influxdb-batch-size":     emitter.BatchSize,
			"current-batch-size":      batchLen,
			"influxdb-batch-duration": emitter.BatchDuration,
			"current-duration":        duration,
		})
		emitter.SubmitBatch(logger)
	}
}

func (emitter *InfluxDBV2Emitter) SubmitBatch(logger lager.Logger) {
	emitter.mu.Lock()
	batchToSubmit := make([]metric.Event, len(emitter.batch))
	copy(batchToSubmit, emitter.batch)
	emitter.batch = make([]metric.Event, 0)
	emitter.lastBatchTime = time.Now()
	emitter.mu.Unlock()
	go emitV2Batch(emitter, logger, batchToSubmit)
}
