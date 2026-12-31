package gclient

import (
	"fmt"
	"net"
	"net/http"
	"time"

	"code.cloudfoundry.org/garden/routes"
	"code.cloudfoundry.org/lager/v3"
	"github.com/concourse/concourse/v8/atc/worker/gardenruntime/gclient/connection"
	"github.com/concourse/concourse/v8/atc/worker/gardenruntime/transport"
	"github.com/concourse/concourse/v8/mtls"
	"github.com/concourse/retryhttp"
	"github.com/tedsuo/rata"
)

// Allows tests to override http.DefaultTransport's IdleConnTimeout. Only
// applies to BasicGardenClientWithRequestTimeout.
var idleConnTimeoutOverride string

type GardenClientFactory struct {
	db                         transport.TransportDB
	logger                     lager.Logger
	workerName                 string
	workerHost                 *string
	retryBackOffFactory        retryhttp.BackOffFactory
	streamClientRequestTimeout time.Duration
	certStore                  *mtls.CertStore
}

func NewGardenClientFactory(
	db transport.TransportDB,
	logger lager.Logger,
	workerName string,
	workerHost *string,
	retryBackOffFactory retryhttp.BackOffFactory,
	streamClientRequestTimeout time.Duration,
	certStore *mtls.CertStore,
) *GardenClientFactory {
	return &GardenClientFactory{
		db:                         db,
		logger:                     logger,
		workerName:                 workerName,
		workerHost:                 workerHost,
		retryBackOffFactory:        retryBackOffFactory,
		streamClientRequestTimeout: streamClientRequestTimeout,
		certStore:                  certStore,
	}
}

func (gcf *GardenClientFactory) NewClient() Client {
	retryer := &transport.UnreachableWorkerRetryer{
		DelegateRetryer: &retryhttp.DefaultRetryer{},
	}

	streamClient := &http.Client{
		Transport: &retryhttp.RetryRoundTripper{
			Logger:         gcf.logger.Session("retryable-http-client"),
			BackOffFactory: gcf.retryBackOffFactory,
			RoundTripper: transport.NewGardenRoundTripper(gcf.workerName, gcf.workerHost, gcf.db,
				mtls.NewClientTransport(gcf.certStore, &http.Transport{DisableKeepAlives: true}, 12*time.Hour)),
			Retryer: retryer,
		},
		Timeout: gcf.streamClientRequestTimeout,
	}

	// Hijacked connections bypass http.Transport, so perform the TLS
	// handshake before retryhttp writes the HTTP/1.1 request.
	dialer := mtls.NewClientDialer(gcf.certStore, &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
	}, 12*time.Hour)
	hijackableClient := &retryhttp.RetryHijackableClient{
		Logger:         gcf.logger.Session("retry-hijackable-client"),
		BackOffFactory: gcf.retryBackOffFactory,
		HijackableClient: transport.NewHijackableClient(gcf.workerName, gcf.db, &retryhttp.BasicHijackableClient{
			Dial:                  dialer.Dial,
			DoHijackCloserFactory: retryhttp.DefaultDoHijackCloserFactory,
		}),
		Retryer: retryer,
	}

	// the request generator's address doesn't matter because it's overwritten by the worker lookup clients
	hijackStreamer := &transport.WorkerHijackStreamer{
		HttpClient:       streamClient,
		HijackableClient: hijackableClient,
		Req:              rata.NewRequestGenerator("https://127.0.0.1:8080", routes.Routes),
	}

	return NewClient(NewRetryableConnection(connection.NewWithHijacker(hijackStreamer, gcf.logger)))
}

// Do not try any client method that requires hijack functionality (streaming logs)!
func BasicGardenClientWithRequestTimeout(logger lager.Logger, requestTimeout time.Duration, address string, certStore *mtls.CertStore) Client {
	httpTransport := http.DefaultTransport.(*http.Transport).Clone()
	// Garden is reached directly on the worker or through the TSA tunnel.
	httpTransport.Proxy = nil
	if idleConnTimeoutOverride != "" {
		timeout, err := time.ParseDuration(idleConnTimeoutOverride)
		if err != nil {
			panic(fmt.Sprintf("invalid idleConnTimeoutOverride: %v", err))
		}
		httpTransport.IdleConnTimeout = timeout
	}

	streamClient := &http.Client{
		Transport: mtls.NewClientTransport(certStore, httpTransport, 12*time.Hour),
		Timeout:   requestTimeout,
	}

	streamer := &transport.WorkerHijackStreamer{
		HttpClient:       streamClient,
		HijackableClient: nil,
		Req:              rata.NewRequestGenerator(address, routes.Routes),
	}

	return NewClient(connection.NewWithHijacker(streamer, logger))
}
