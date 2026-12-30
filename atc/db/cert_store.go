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
	// GetCerts returns the client and server identities and all unexpired CAs.
	// It prepares replacement keys five days before expiry and switches to
	// them when the current identities have 48 hours or less remaining.
	GetCerts() (tls.Certificate, tls.Certificate, *x509.CertPool, error)

	// GetCertsWithCAs returns the same identities with individual CA certificates
	// for callers that need to serialize the trust bundle.
	GetCertsWithCAs() (tls.Certificate, tls.Certificate, []*x509.Certificate, error)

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

func (c *certStore) GetCerts() (tls.Certificate, tls.Certificate, *x509.CertPool, error) {
	client, server, cas, err := c.GetCertsWithCAs()
	if err != nil {
		return tls.Certificate{}, tls.Certificate{}, nil, err
	}

	pool := x509.NewCertPool()
	for _, ca := range cas {
		pool.AddCert(ca)
	}
	return client, server, pool, nil
}

type mtlsCertSet struct {
	client, server tls.Certificate
	ca             *x509.Certificate
}

func (c *certStore) GetCertsWithCAs() (tls.Certificate, tls.Certificate, []*x509.Certificate, error) {
	sets, err := c.readCerts()
	if err != nil {
		return tls.Certificate{}, tls.Certificate{}, nil, err
	}

	if len(sets) == 0 || time.Until(sets[len(sets)-1].ca.NotAfter) <= 5*24*time.Hour {
		if err := c.RotateCerts(); err != nil {
			return tls.Certificate{}, tls.Certificate{}, nil, err
		}

		sets, err = c.readCerts()
		if err != nil {
			return tls.Certificate{}, tls.Certificate{}, nil, err
		}
		if len(sets) == 0 {
			return tls.Certificate{}, tls.Certificate{}, nil, errors.New("no active mTLS certificates after rotation")
		}
	}

	cas := make([]*x509.Certificate, len(sets))
	for i := range sets {
		cas[i] = sets[i].ca
	}
	current := selectCertSet(sets, time.Now())
	return current.client, current.server, cas, nil
}

// Sets are ordered by expiry. Keep the oldest pair outside the two-day
// window, falling back to the newest pair if all are about to expire.
func selectCertSet(sets []mtlsCertSet, now time.Time) *mtlsCertSet {
	for i := range sets {
		if sets[i].ca.NotAfter.Sub(now) > 48*time.Hour {
			return &sets[i]
		}
	}
	return &sets[len(sets)-1]
}

func (c *certStore) readCerts() ([]mtlsCertSet, error) {
	rows, err := psql.Select("client_key", "server_key", "ca_cert", "cert_chain").
		From("mtls_certs").
		Where("expires_at > CURRENT_TIMESTAMP").
		OrderBy("expires_at ASC", "id ASC").
		RunWith(c.conn).Query()
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var sets []mtlsCertSet
	for rows.Next() {
		var clientKey, serverKey, caDER, chain []byte
		err := rows.Scan(&clientKey, &serverKey, &caDER, &chain)
		if err != nil {
			return nil, err
		}

		for _, field := range []*[]byte{&clientKey, &serverKey, &caDER, &chain} {
			var enc encryption.EmbeddedColumn
			err := json.Unmarshal(*field, &enc)
			if err != nil {
				return nil, err
			}

			*field, err = enc.Decrypt(c.es)
			if err != nil {
				return nil, err
			}
		}

		ca, err := x509.ParseCertificate(caDER)
		if err != nil {
			return nil, err
		}

		set := mtlsCertSet{ca: ca}
		for i, key := range [][]byte{clientKey, serverKey} {
			block, rest := pem.Decode(chain)
			if block == nil || block.Type != "CERTIFICATE" {
				return nil, errors.New("invalid mTLS certificate bundle")
			}

			cert, err := tls.X509KeyPair(
				pem.EncodeToMemory(block),
				pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}),
			)

			if err != nil {
				return nil, err
			}

			if i == 0 {
				set.client = cert
			} else {
				set.server = cert
			}
			chain = rest
		}

		if len(chain) > 0 {
			return nil, errors.New("unexpected trailing mTLS certificate data")
		}
		sets = append(sets, set)
	}

	return sets, rows.Err()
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
	client, server, ca, err := mtls.GenerateServerAndClientCerts(now.Add(-5*time.Minute), now.AddDate(0, 0, 45))
	if err != nil {
		return err
	}

	return c.storeCerts(client, server, ca)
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
