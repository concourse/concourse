package mtlsserver

import (
	"net/http"

	"code.cloudfoundry.org/lager/v3"
	"github.com/concourse/concourse/v8/atc/db"
	"github.com/concourse/concourse/v8/mtls"
)

type Server struct {
	logger    lager.Logger
	certStore db.CertStore
}

func NewServer(
	logger lager.Logger,
	certStore db.CertStore,
) *Server {
	return &Server{
		logger:    logger,
		certStore: certStore,
	}
}

func (s *Server) GetMTLSCerts(w http.ResponseWriter, r *http.Request) {
	hLog := s.logger.Session("mtls")
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")

	client, server, cas, err := s.certStore.GetCertsWithCAs()
	if err != nil {
		hLog.Error("failed-to-get-mtls-certs", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	body, err := mtls.MarshalCertsWithCAs(client, server, cas)
	if err != nil {
		hLog.Error("failed-to-encode-mtls-certs", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	if _, err := w.Write(body); err != nil {
		hLog.Error("failed-to-write-mtls-certs", err)
	}
}
