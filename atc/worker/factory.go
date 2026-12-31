package worker

import (
	"net/http"
	"time"

	"code.cloudfoundry.org/lager/v3"
	"github.com/concourse/concourse/v8/atc/db"
	"github.com/concourse/concourse/v8/atc/runtime"
	"github.com/concourse/concourse/v8/atc/worker/gardenruntime"
	"github.com/concourse/concourse/v8/atc/worker/gardenruntime/gclient"
	"github.com/concourse/concourse/v8/atc/worker/gardenruntime/transport"
	"github.com/concourse/concourse/v8/mtls"
	bclient "github.com/concourse/concourse/v8/worker/baggageclaim/client"
	"github.com/concourse/retryhttp"
)

type Factory interface {
	NewWorker(lager.Logger, db.Worker) runtime.Worker
}

type DefaultFactory struct {
	DB DB

	Streamer Streamer

	CertStore                         *mtls.CertStore
	GardenRequestTimeout              time.Duration
	BaggageclaimResponseHeaderTimeout time.Duration
	HTTPRetryTimeout                  time.Duration
}

func (f DefaultFactory) NewWorker(logger lager.Logger, dbWorker db.Worker) runtime.Worker {
	return f.newGardenWorker(logger, dbWorker)
}

func (f DefaultFactory) newGardenWorker(logger lager.Logger, dbWorker db.Worker) *gardenruntime.Worker {
	gcf := gclient.NewGardenClientFactory(
		f.DB.WorkerFactory,
		logger.Session("garden-connection"),
		dbWorker.Name(),
		dbWorker.GardenAddr(),
		retryhttp.NewExponentialBackOffFactory(f.HTTPRetryTimeout),
		f.GardenRequestTimeout,
		f.CertStore,
	)
	gClient := gcf.NewClient()
	bcClient := bclient.New("", transport.NewBaggageclaimRoundTripper(
		dbWorker.Name(),
		dbWorker.BaggageclaimURL(),
		f.DB.WorkerFactory,
		mtls.NewClientTransport(f.CertStore, &http.Transport{
			DisableKeepAlives:     true,
			ResponseHeaderTimeout: f.BaggageclaimResponseHeaderTimeout,
		}, 12*time.Hour),
	))

	return gardenruntime.NewWorker(
		dbWorker,
		gClient,
		bcClient,
		f.DB.ToGardenRuntimeDB(),
		f.Streamer,
	)
}
