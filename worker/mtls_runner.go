package worker

import (
	"context"
	"os"
	"time"

	"code.cloudfoundry.org/lager/v3"
	"code.cloudfoundry.org/lager/v3/lagerctx"
	"github.com/concourse/concourse/v8/mtls"
)

// MTLSRunner periodically refreshes the worker's mTLS credentials from the TSA.
type MTLSRunner struct {
	logger    lager.Logger
	interval  time.Duration
	tsaClient TSAClient
	certStore *mtls.CertStore
}

func NewMTLSRunner(logger lager.Logger, interval time.Duration, tsaClient TSAClient, certStore *mtls.CertStore) *MTLSRunner {
	return &MTLSRunner{
		logger:    logger,
		interval:  interval,
		tsaClient: tsaClient,
		certStore: certStore,
	}
}

func (runner *MTLSRunner) Run(signals <-chan os.Signal, ready chan<- struct{}) error {
	ticker := time.NewTicker(runner.interval)
	defer ticker.Stop()

	ctx, cancel := context.WithCancel(lagerctx.NewContext(context.Background(), runner.logger))
	defer cancel()

	// A signal must also interrupt an in-flight TSA request.
	go func() {
		select {
		case <-signals:
			cancel()
		case <-ctx.Done():
		}
	}()

	close(ready)

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			client, server, roots, err := runner.tsaClient.GetMTLSCerts(ctx)
			if ctx.Err() != nil {
				return nil
			}
			if err != nil {
				runner.logger.Error("failed-to-get-mtls-certs", err)
				continue
			}

			runner.certStore.Set(client, server, roots)
			runner.logger.Info("mtls-certs-refreshed")
		}
	}
}
