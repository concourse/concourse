package mtlslifecycler

import (
	"context"

	"code.cloudfoundry.org/lager/v3"
	"github.com/concourse/concourse/v8/atc/component"
	"github.com/concourse/concourse/v8/atc/db"
	"github.com/concourse/concourse/v8/mtls"
)

var _ component.Runnable = (*lifecycler)(nil)

type lifecycler struct {
	logger    lager.Logger
	dbCerts   db.CertStore
	certStore *mtls.CertStore
}

func NewLifecycler(logger lager.Logger, dbCertStore db.CertStore, certStore *mtls.CertStore) *lifecycler {
	return &lifecycler{
		logger:    logger,
		dbCerts:   dbCertStore,
		certStore: certStore,
	}
}

func (l *lifecycler) Run(ctx context.Context) error {
	l.logger.Debug("starting")
	defer l.logger.Debug("finished")
	client, server, roots, err := l.dbCerts.GetCerts()
	if err != nil {
		return err
	}

	l.certStore.Set(client, server, roots)
	return nil
}
