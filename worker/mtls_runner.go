package worker

import (
	"context"
	"os"
	"time"

	"code.cloudfoundry.org/clock"
	"code.cloudfoundry.org/lager/v3"
	"code.cloudfoundry.org/lager/v3/lagerctx"
	"github.com/concourse/concourse/v8/mtls"
)

// MTLSRunner fetches and periodically refreshes the worker's mTLS credentials from the TSA.
type MTLSRunner struct {
	logger    lager.Logger
	clock     clock.Clock
	interval  time.Duration
	tsaClient TSAClient
	certStore *mtls.CertStore
}

func NewMTLSRunner(logger lager.Logger, clock clock.Clock, interval time.Duration, tsaClient TSAClient, certStore *mtls.CertStore) *MTLSRunner {
	return &MTLSRunner{
		logger:    logger,
		clock:     clock,
		interval:  interval,
		tsaClient: tsaClient,
		certStore: certStore,
	}
}

func (runner *MTLSRunner) Run(signals <-chan os.Signal, ready chan<- struct{}) error {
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

	for {
		client, server, pool, err := runner.tsaClient.GetMTLSCerts(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err == nil {
			runner.certStore.Set(client, server, pool)
			runner.logger.Info("mtls-certs-retrieved")
			break
		}

		runner.logger.Error("failed-to-get-mtls-certs", err)
		select {
		case <-ctx.Done():
			return nil
		case <-runner.clock.After(5 * time.Second):
		}
	}

	timer := runner.clock.NewTimer(runner.interval)
	defer timer.Stop()
	close(ready)

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C():
			client, server, roots, err := runner.tsaClient.GetMTLSCerts(ctx)
			if ctx.Err() != nil {
				return nil
			}
			if err != nil {
				runner.logger.Error("failed-to-get-mtls-certs", err)
				timer.Reset(5 * time.Minute)
				continue
			}

			runner.certStore.Set(client, server, roots)
			runner.logger.Info("mtls-certs-refreshed")
			timer.Reset(runner.interval)
		}
	}
}
