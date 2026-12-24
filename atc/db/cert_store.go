package db

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"time"

	"code.cloudfoundry.org/lager/v3"

	"github.com/concourse/concourse/v8/atc/db/encryption"
	"github.com/concourse/concourse/v8/atc/db/lock"
	"github.com/concourse/concourse/v8/mtls"
)

//counterfeiter:generate . CertStore
type CertStore interface {
	// Returns one or more (two during a rotation period) sets of client,
	// server, and CA certs for mTLS. Client and server pairs are ordered from
	// oldest to newest. Certificates expire after 45 days. If there are no
	// certificates, an error is returned.
	GetCerts() ([]tls.Certificate, []tls.Certificate, *x509.CertPool, error)

	// If the current set of certificates expires in 5 days or less, new ones
	// are generated and stored.
	RotateCerts() error

	// Deletes any certs that have passed their expiry from the database.
	DeleteExpiredCerts() error
}

func NewCertStore(conn DbConn, lockFactory lock.LockFactory, logger lager.Logger) CertStore {
	return &certStore{
		conn:        conn,
		lockFactory: lockFactory,
		logger:      logger,
		es:          conn.EncryptionStrategy(),
	}
}

type certStore struct {
	conn        DbConn
	lockFactory lock.LockFactory
	es          encryption.Strategy
	logger      lager.Logger
}

func (c *certStore) GetCerts() ([]tls.Certificate, []tls.Certificate, *x509.CertPool, error) {
	clients, servers, pool, err := c.readCerts()
	if err != nil {
		return nil, nil, nil, err
	}

	if len(clients) > 0 {
		return clients, servers, pool, nil
	}

	err = c.RotateCerts()
	if err != nil {
		return nil, nil, nil, err
	}

	clients, servers, pool, err = c.readCerts()
	if err != nil {
		return nil, nil, nil, err
	}

	if len(clients) == 0 {
		return nil, nil, nil, errors.New("no active mTLS certificates after rotation")
	}

	if len(clients) != len(servers) {
		return nil, nil, nil, errors.New("mismatched number of client and server certs")
	}

	return clients, servers, pool, nil
}

func (c *certStore) readCerts() ([]tls.Certificate, []tls.Certificate, *x509.CertPool, error) {
	rows, err := psql.Select("client_key", "server_key", "ca_cert", "cert_chain").
		From("mtls_certs").
		Where("expires_at > CURRENT_TIMESTAMP").
		OrderBy("expires_at ASC", "id ASC").
		RunWith(c.conn).Query()
	if err != nil {
		return nil, nil, nil, err
	}
	defer rows.Close()

	var clients, servers []tls.Certificate
	pool := x509.NewCertPool()
	for rows.Next() {
		var clientKey, serverKey, caDER, chain []byte
		err := rows.Scan(&clientKey, &serverKey, &caDER, &chain)
		if err != nil {
			return nil, nil, nil, err
		}

		for _, field := range []*[]byte{&clientKey, &serverKey, &caDER, &chain} {
			var enc encryption.EmbeddedColumn
			err := json.Unmarshal(*field, &enc)
			if err != nil {
				return nil, nil, nil, err
			}

			*field, err = enc.Decrypt(c.es)
			if err != nil {
				return nil, nil, nil, err
			}
		}

		ca, err := x509.ParseCertificate(caDER)
		if err != nil {
			return nil, nil, nil, err
		}

		pool.AddCert(ca)

		for i, key := range [][]byte{clientKey, serverKey} {
			block, rest := pem.Decode(chain)
			if block == nil || block.Type != "CERTIFICATE" {
				return nil, nil, nil, errors.New("invalid mTLS certificate bundle")
			}

			cert, err := tls.X509KeyPair(
				pem.EncodeToMemory(block),
				pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}),
			)

			if err != nil {
				return nil, nil, nil, err
			}

			if i == 0 {
				clients = append(clients, cert)
			} else {
				servers = append(servers, cert)
			}
			chain = rest
		}

		if len(chain) > 0 {
			return nil, nil, nil, errors.New("unexpected trailing mTLS certificate data")
		}
	}

	err = rows.Err()
	if err != nil {
		return nil, nil, nil, err
	}

	return clients, servers, pool, nil
}

func (c *certStore) RotateCerts() error {
	logger := c.logger.Session("rotate-certs")
	for {
		l, acquired, err := c.lockFactory.Acquire(logger, lock.NewMTLSCertsLockID())
		if err != nil {
			return err
		}

		if acquired {
			defer l.Release()
			break
		}

		time.Sleep(1 * time.Second)
	}

	// Check if there is already a valid cert that isn't expiring in 5 days or less
	rows, err := psql.Select("id", "expires_at").
		From("mtls_certs").
		Where("expires_at > CURRENT_TIMESTAMP + INTERVAL '5 days'").
		Limit(1).
		RunWith(c.conn).Query()
	if err != nil {
		return err
	}

	fresh := rows.Next()
	err = rows.Close()
	if err != nil {
		return err
	}

	err = rows.Err()
	if err != nil {
		return err
	}

	if fresh {
		return nil
	}

	logger.Info("rotating-mtls-certs")
	now := time.Now().UTC()
	server, client, ca, err := mtls.GenerateServerAndClientCerts(now.Add(-5*time.Minute), now.AddDate(0, 0, 45))
	if err != nil {
		return err
	}

	return c.storeCerts(server, client, ca)
}

func (c *certStore) storeCerts(client, server tls.Certificate, ca *x509.Certificate) error {
	var chain bytes.Buffer
	fields := make([][]byte, 0, 4)
	for _, cert := range []tls.Certificate{client, server} {
		key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
		if err != nil {
			return err
		}
		fields = append(fields, key)

		err = pem.Encode(&chain, &pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]})
		if err != nil {
			return err
		}
	}

	fields = append(fields, ca.Raw, chain.Bytes())
	for i, field := range fields {
		encoded, err := encryption.EncryptEmbeddedColumn(c.es, field)
		if err != nil {
			return err
		}
		fields[i] = encoded
	}
	_, err := psql.Insert("mtls_certs").
		Columns("client_key", "server_key", "ca_cert", "cert_chain", "expires_at").
		Values(fields[0], fields[1], fields[2], fields[3], ca.NotAfter.UTC()).RunWith(c.conn).Exec()

	return err
}

func (c *certStore) DeleteExpiredCerts() error {
	_, err := psql.Delete("mtls_certs").
		Where("expires_at <= CURRENT_TIMESTAMP").RunWith(c.conn).Exec()
	return err
}
