package mtls

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
)

type KeyPair struct {
	Cert string `json:"cert"`
	Key  string `json:"key"`
}

type CertResponse struct {
	Clients []KeyPair `json:"clients"`
	Servers []KeyPair `json:"servers"`
	CACerts []string  `json:"ca_certs"`
}

// MarshalCerts encodes ordered client and server key pairs and their signing CAs as JSON.
func MarshalCerts(clients, servers []tls.Certificate, roots *x509.CertPool) ([]byte, error) {
	if len(clients) == 0 || len(clients) != len(servers) || roots == nil {
		return nil, errors.New("incomplete mTLS certificate set")
	}

	var response CertResponse
	seen := make(map[string]bool)
	for i, client := range clients {
		ca, err := response.addPair(client, servers[i], roots)
		if err != nil {
			return nil, err
		}

		// CertPool cannot export its roots. Each active set has a client
		// signed directly by its CA, so recover the CA from the verified chain.
		if !seen[string(ca.Raw)] {
			seen[string(ca.Raw)] = true
			response.CACerts = append(response.CACerts, certPEM(ca.Raw))
		}
	}
	return json.Marshal(response)
}

// MarshalCertsWithCAs includes every trusted CA during rotation, even when
// the selected client and server are both signed by just one of them.
func MarshalCertsWithCAs(client, server tls.Certificate, cas []*x509.Certificate) ([]byte, error) {
	roots := x509.NewCertPool()
	var response CertResponse
	seen := make(map[string]bool)
	for _, ca := range cas {
		if ca == nil {
			return nil, errors.New("missing mTLS CA certificate")
		}
		if !seen[string(ca.Raw)] {
			seen[string(ca.Raw)] = true
			roots.AddCert(ca)
			response.CACerts = append(response.CACerts, certPEM(ca.Raw))
		}
	}

	if _, err := response.addPair(client, server, roots); err != nil {
		return nil, err
	}
	return json.Marshal(response)
}

func (r *CertResponse) addPair(client, server tls.Certificate, roots *x509.CertPool) (*x509.Certificate, error) {
	clientPair, ca, err := encodeKeyPair(client, roots, x509.ExtKeyUsageClientAuth)
	if err != nil {
		return nil, err
	}
	serverPair, _, err := encodeKeyPair(server, roots, x509.ExtKeyUsageServerAuth)
	if err != nil {
		return nil, err
	}
	r.Clients = append(r.Clients, clientPair)
	r.Servers = append(r.Servers, serverPair)
	return ca, nil
}

// UnmarshalCerts decodes all client and server key pairs in response order
// and builds a trust pool from the supplied CA certificates.
func UnmarshalCerts(data []byte) ([]tls.Certificate, []tls.Certificate, *x509.CertPool, error) {
	var response CertResponse
	if err := json.Unmarshal(data, &response); err != nil {
		return nil, nil, nil, fmt.Errorf("decode mTLS certificates: %w", err)
	}
	if len(response.Clients) == 0 || len(response.Clients) != len(response.Servers) || len(response.CACerts) == 0 {
		return nil, nil, nil, errors.New("incomplete mTLS certificate set")
	}

	roots := x509.NewCertPool()
	for i, ca := range response.CACerts {
		if !roots.AppendCertsFromPEM([]byte(ca)) {
			return nil, nil, nil, fmt.Errorf("invalid mTLS CA certificate at index %d", i)
		}
	}

	clients := make([]tls.Certificate, len(response.Clients))
	servers := make([]tls.Certificate, len(response.Servers))
	for i, client := range response.Clients {
		var err error
		clients[i], err = tls.X509KeyPair([]byte(client.Cert), []byte(client.Key))
		if err != nil {
			return nil, nil, nil, fmt.Errorf("parse mTLS client key pair at index %d: %w", i, err)
		}
		server := response.Servers[i]
		servers[i], err = tls.X509KeyPair([]byte(server.Cert), []byte(server.Key))
		if err != nil {
			return nil, nil, nil, fmt.Errorf("parse mTLS server key pair at index %d: %w", i, err)
		}
	}
	return clients, servers, roots, nil
}

func encodeKeyPair(cert tls.Certificate, roots *x509.CertPool, usage x509.ExtKeyUsage) (KeyPair, *x509.Certificate, error) {
	if len(cert.Certificate) == 0 {
		return KeyPair{}, nil, errors.New("missing mTLS certificate")
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return KeyPair{}, nil, err
	}
	chains, err := leaf.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{usage}})
	if err != nil {
		return KeyPair{}, nil, err
	}
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		return KeyPair{}, nil, err
	}
	return KeyPair{
		Cert: certPEM(leaf.Raw),
		Key:  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})),
	}, chains[0][len(chains[0])-1], nil
}

func certPEM(der []byte) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}
