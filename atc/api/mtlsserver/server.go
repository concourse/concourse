package mtlsserver

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"

	"code.cloudfoundry.org/lager/v3"
	"github.com/concourse/concourse/v8/atc/db"
)

type keyPair struct {
	Cert string `json:"cert"`
	Key  string `json:"key"`
}

type certResponse struct {
	Clients []keyPair `json:"clients"`
	Servers []keyPair `json:"servers"`
	CACerts []string  `json:"ca_certs"`
}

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

	clients, servers, caPool, err := s.certStore.GetCerts()
	if err != nil {
		hLog.Error("failed-to-get-mtls-certs", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	body, err := marshalCerts(clients, servers, caPool)
	if err != nil {
		hLog.Error("failed-to-encode-mtls-certs", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	if _, err := w.Write(body); err != nil {
		hLog.Error("failed-to-write-mtls-certs", err)
	}
}

func marshalCerts(clients, servers []tls.Certificate, roots *x509.CertPool) ([]byte, error) {
	if len(clients) == 0 || len(clients) != len(servers) || roots == nil {
		return nil, errors.New("incomplete mTLS certificate set")
	}

	var response certResponse
	seen := make(map[string]bool)
	for i, client := range clients {
		clientPair, ca, err := encodeKeyPair(client, roots, x509.ExtKeyUsageClientAuth)
		if err != nil {
			return nil, err
		}
		serverPair, _, err := encodeKeyPair(servers[i], roots, x509.ExtKeyUsageServerAuth)
		if err != nil {
			return nil, err
		}
		response.Clients = append(response.Clients, clientPair)
		response.Servers = append(response.Servers, serverPair)

		// CertPool cannot export its roots. Each active set has a client
		// signed directly by its CA, so recover the CA from the verified chain.
		if !seen[string(ca.Raw)] {
			seen[string(ca.Raw)] = true
			response.CACerts = append(response.CACerts, certPEM(ca.Raw))
		}
	}
	return json.Marshal(response)
}

func encodeKeyPair(cert tls.Certificate, roots *x509.CertPool, usage x509.ExtKeyUsage) (keyPair, *x509.Certificate, error) {
	if len(cert.Certificate) == 0 {
		return keyPair{}, nil, errors.New("missing mTLS certificate")
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return keyPair{}, nil, err
	}
	chains, err := leaf.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{usage}})
	if err != nil {
		return keyPair{}, nil, err
	}
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		return keyPair{}, nil, err
	}
	return keyPair{
		Cert: certPEM(leaf.Raw),
		Key:  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})),
	}, chains[0][len(chains[0])-1], nil
}

func certPEM(der []byte) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}
