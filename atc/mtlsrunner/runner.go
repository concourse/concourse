package mtlsrunner

import (
	"os"
	"time"

	"code.cloudfoundry.org/clock"
	"code.cloudfoundry.org/lager/v3"
	"github.com/concourse/concourse/v8/atc/db"
	"github.com/concourse/concourse/v8/mtls"
	"github.com/tedsuo/ifrit"
)

var _ ifrit.Runner = (*runner)(nil)

type runner struct {
	logger    lager.Logger
	clock     clock.Clock
	dbCerts   db.CertStore
	certStore *mtls.CertStore
}

func NewRunner(logger lager.Logger, clock clock.Clock, dbCertStore db.CertStore, certStore *mtls.CertStore) *runner {
	return &runner{
		logger:    logger,
		clock:     clock,
		dbCerts:   dbCertStore,
		certStore: certStore,
	}
}

func (r *runner) Run(signals <-chan os.Signal, ready chan<- struct{}) error {
	ticker := r.clock.NewTicker(12 * time.Hour)
	defer ticker.Stop()
	close(ready)

	for {
		select {
		case <-signals:
			return nil
		case <-ticker.C():
			if err := r.Refresh(); err != nil {
				r.logger.Error("failed-to-refresh-mtls-certs", err)
			}
		}
	}
}

// Refresh initializes the ATC's local store at startup and replaces it on each tick.
func (r *runner) Refresh() error {
	r.logger.Debug("starting")
	defer r.logger.Debug("finished")
	client, server, roots, err := r.dbCerts.GetCerts()
	if err != nil {
		return err
	}

	r.certStore.Set(client, server, roots)
	return nil
}
