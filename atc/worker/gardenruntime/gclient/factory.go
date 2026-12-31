package gclient

import (
	"fmt"
	"net"
	"net/http"
	"time"

	"code.cloudfoundry.org/garden/routes"
	"code.cloudfoundry.org/lager/v3"
	"github.com/concourse/concourse/v8/atc/db"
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
	worker                     db.Worker
	retryBackOffFactory        retryhttp.BackOffFactory
	streamClientRequestTimeout time.Duration
	certStore                  *mtls.CertStore
}

func NewGardenClientFactory(
	workerDB transport.TransportDB,
	logger lager.Logger,
	worker db.Worker,
	retryBackOffFactory retryhttp.BackOffFactory,
	streamClientRequestTimeout time.Duration,
	certStore *mtls.CertStore,
) *GardenClientFactory {
	return &GardenClientFactory{
		db:                         workerDB,
		logger:                     logger,
		worker:                     worker,
		retryBackOffFactory:        retryBackOffFactory,
		streamClientRequestTimeout: streamClientRequestTimeout,
		certStore:                  certStore,
	}
}

func (gcf *GardenClientFactory) NewClient() Client {
	retryer := &transport.UnreachableWorkerRetryer{
		DelegateRetryer: &retryhttp.DefaultRetryer{},
	}

	endpoint := transport.NewGardenEndpoint(gcf.worker, gcf.db)
	plain := &http.Transport{DisableKeepAlives: true}
	var secure http.RoundTripper
	var secureHijacker retryhttp.HijackableClient
	if gcf.certStore != nil {
		secure = mtls.NewClientTransport(gcf.certStore, plain, 12*time.Hour)
		// Hijacked connections bypass http.Transport, so perform the TLS
		// handshake before retryhttp writes the HTTP/1.1 request.
		dialer := mtls.NewClientDialer(gcf.certStore, &net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}, 12*time.Hour)
		secureHijacker = &retryhttp.BasicHijackableClient{
			Dial:                  dialer.Dial,
			DoHijackCloserFactory: retryhttp.DefaultDoHijackCloserFactory,
		}
	}

	streamClient := &http.Client{
		Transport: &retryhttp.RetryRoundTripper{
			Logger:         gcf.logger.Session("retryable-http-client"),
			BackOffFactory: gcf.retryBackOffFactory,
			RoundTripper:   transport.NewGardenRoundTripper(endpoint, plain, secure),
			Retryer:        retryer,
		},
		Timeout: gcf.streamClientRequestTimeout,
	}

	hijackableClient := &retryhttp.RetryHijackableClient{
		Logger:           gcf.logger.Session("retry-hijackable-client"),
		BackOffFactory:   gcf.retryBackOffFactory,
		HijackableClient: transport.NewHijackableClient(endpoint, retryhttp.DefaultHijackableClient, secureHijacker),
		Retryer:          retryer,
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
func BasicGardenClientWithRequestTimeout(logger lager.Logger, requestTimeout time.Duration, address string, useMTLS bool, certStore *mtls.CertStore) Client {
	httpTransport := http.DefaultTransport.(*http.Transport).Clone()
	if useMTLS {
		httpTransport.Proxy = nil
	}
	if idleConnTimeoutOverride != "" {
		timeout, err := time.ParseDuration(idleConnTimeoutOverride)
		if err != nil {
			panic(fmt.Sprintf("invalid idleConnTimeoutOverride: %v", err))
		}
		httpTransport.IdleConnTimeout = timeout
	}

	var rt http.RoundTripper = httpTransport
	if useMTLS {
		rt = mtls.NewClientTransport(certStore, httpTransport, 12*time.Hour)
	}

	streamClient := &http.Client{
		Transport: rt,
		Timeout:   requestTimeout,
	}

	streamer := &transport.WorkerHijackStreamer{
		HttpClient:       streamClient,
		HijackableClient: nil,
		Req:              rata.NewRequestGenerator(address, routes.Routes),
	}

	return NewClient(connection.NewWithHijacker(streamer, logger))
}
