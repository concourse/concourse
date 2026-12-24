package mtls

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"time"
)

const serverName = "concourse-worker-endpoint"

// Returns a pair of mTLS certificates (separate client and server), and their
// public CA. The private key for the CA is not stored beyond its usage to
// create the client and server certificates.
func GenerateServerAndClientCerts(notBefore, notAfter time.Time) (client, server tls.Certificate, ca *x509.Certificate, err error) {
	caKey, ca, err := generateCA(notBefore, notAfter)
	if err != nil {
		return tls.Certificate{}, tls.Certificate{}, nil, err
	}

	client, err = generateClientCert(caKey, ca)
	if err != nil {
		return tls.Certificate{}, tls.Certificate{}, nil, err
	}

	server, err = generateServerCert(caKey, ca)
	if err != nil {
		return tls.Certificate{}, tls.Certificate{}, nil, err
	}

	return client, server, ca, nil
}

func generateCA(notBefore, notAfter time.Time) (*ecdsa.PrivateKey, *x509.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}

	template := &x509.Certificate{
		Subject:   pkix.Name{CommonName: "Concourse Internal CA"},
		NotBefore: notBefore,
		NotAfter:  notAfter,
		KeyUsage:  x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		// CA Usage only
		BasicConstraintsValid: true,
		IsCA:                  true,
		// Prevent intermediate CA's
		MaxPathLenZero: true,
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}

	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, err
	}

	return key, cert, nil
}

func generateServerCert(caKey *ecdsa.PrivateKey, ca *x509.Certificate) (tls.Certificate, error) {
	return generateLeafCert(caKey, ca, &x509.Certificate{
		Subject:     pkix.Name{CommonName: serverName},
		DNSNames:    []string{serverName},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	})
}

func generateClientCert(caKey *ecdsa.PrivateKey, ca *x509.Certificate) (tls.Certificate, error) {
	return generateLeafCert(caKey, ca, &x509.Certificate{
		Subject:     pkix.Name{CommonName: "Concourse Internal Client"},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	})
}

func generateLeafCert(caKey *ecdsa.PrivateKey, ca, template *x509.Certificate) (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}

	template.NotBefore = ca.NotBefore
	template.NotAfter = ca.NotAfter
	template.KeyUsage = x509.KeyUsageDigitalSignature
	der, err := x509.CreateCertificate(rand.Reader, template, ca, &key.PublicKey, caKey)
	if err != nil {
		return tls.Certificate{}, err
	}

	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return tls.Certificate{}, err
	}

	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, nil
}
