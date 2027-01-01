package db_test

import (
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/pem"
	"errors"
	"sync"
	"time"

	"github.com/concourse/concourse/v8/atc/db"
	"github.com/concourse/concourse/v8/atc/db/encryption"
	"github.com/concourse/concourse/v8/atc/db/lock"
	"github.com/concourse/concourse/v8/atc/db/lock/lockfakes"
	"github.com/concourse/concourse/v8/atc/metric"
	"github.com/concourse/concourse/v8/mtls"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Cert Store", func() {
	encryptField := func(field []byte) []byte {
		GinkgoHelper()
		encoded, err := encryption.EncryptEmbeddedColumn(dbConn.EncryptionStrategy(), field)
		Expect(err).NotTo(HaveOccurred())
		return encoded
	}

	insertCerts := func(expiresInDays int) (tls.Certificate, tls.Certificate, *x509.Certificate) {
		GinkgoHelper()
		expiresAt := time.Now().UTC().AddDate(0, 0, expiresInDays)
		client, server, ca, err := mtls.GenerateServerAndClientCerts(expiresAt.AddDate(0, 0, -45), expiresAt)
		Expect(err).NotTo(HaveOccurred())

		clientKey, err := x509.MarshalPKCS8PrivateKey(client.PrivateKey)
		Expect(err).NotTo(HaveOccurred())
		serverKey, err := x509.MarshalPKCS8PrivateKey(server.PrivateKey)
		Expect(err).NotTo(HaveOccurred())
		chain := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: client.Certificate[0]})
		chain = append(chain, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate[0]})...)

		_, err = psql.Insert("mtls_certs").
			Columns("client_key", "server_key", "ca_cert", "cert_chain", "expires_at").
			Values(encryptField(clientKey), encryptField(serverKey), encryptField(ca.Raw), encryptField(chain), ca.NotAfter).
			RunWith(dbConn).Exec()
		Expect(err).NotTo(HaveOccurred())
		return client, server, ca
	}

	storedExpirations := func() []time.Time {
		GinkgoHelper()
		rows, err := psql.Select("expires_at").From("mtls_certs").OrderBy("id").RunWith(dbConn).Query()
		Expect(err).NotTo(HaveOccurred())
		defer rows.Close()

		var expirations []time.Time
		for rows.Next() {
			var expiresAt time.Time
			Expect(rows.Scan(&expiresAt)).To(Succeed())
			expirations = append(expirations, expiresAt.UTC())
		}
		Expect(rows.Err()).NotTo(HaveOccurred())
		return expirations
	}

	BeforeEach(func() {
		Expect(storedExpirations()).To(BeEmpty())
	})

	Describe("GetCerts", func() {
		It("creates and returns usable credentials when none exist", func() {
			client, server, pool, err := certStore.GetCerts()
			Expect(err).NotTo(HaveOccurred())
			Expect(pool).NotTo(BeNil())
			_, err = client.Leaf.Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
			Expect(err).NotTo(HaveOccurred())
			_, err = server.Leaf.Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
			Expect(err).NotTo(HaveOccurred())
			Expect(storedExpirations()).To(HaveExactElements(client.Leaf.NotAfter))
		})

		It("keeps a single set when six days remain and excludes expired CAs", func() {
			_, _, expired := insertCerts(-1)
			client, server, ca := insertCerts(6)
			expectedPool := x509.NewCertPool()
			expectedPool.AddCert(ca)

			gotClient, gotServer, pool, err := certStore.GetCerts()
			Expect(err).NotTo(HaveOccurred())
			Expect(gotClient.Certificate).To(Equal(client.Certificate))
			Expect(gotServer.Certificate).To(Equal(server.Certificate))
			Expect(pool.Equal(expectedPool)).To(BeTrue())
			Expect(storedExpirations()).To(HaveExactElements(expired.NotAfter, ca.NotAfter))
		})

		It("prepares a replacement only once and keeps the current keys with four days remaining", func() {
			client, server, ca := insertCerts(4)

			gotClient, gotServer, pool, err := certStore.GetCerts()
			Expect(err).NotTo(HaveOccurred())
			Expect(gotClient.Certificate).To(Equal(client.Certificate))
			Expect(gotServer.Certificate).To(Equal(server.Certificate))

			gotClient, gotServer, cas, err := certStore.GetCertsWithCAs()
			Expect(err).NotTo(HaveOccurred())
			Expect(gotClient.Certificate).To(Equal(client.Certificate))
			Expect(gotServer.Certificate).To(Equal(server.Certificate))
			Expect(cas).To(HaveLen(2))
			Expect(cas[0].Raw).To(Equal(ca.Raw))
			Expect(cas[1].NotAfter).To(BeTemporally(">", ca.NotAfter))
			expectedPool := x509.NewCertPool()
			expectedPool.AddCert(ca)
			expectedPool.AddCert(cas[1])
			Expect(pool.Equal(expectedPool)).To(BeTrue())
			Expect(storedExpirations()).To(HaveExactElements(ca.NotAfter, cas[1].NotAfter))
		})

		It("shares one replacement when two ATCs refresh concurrently inside the switch window", func() {
			_, _, oldCA := insertCerts(1)
			otherConn := postgresRunner.OpenConn()
			defer otherConn.Close()
			var lockConns [lock.FactoryCount]*sql.DB
			for i := range lockConns {
				lockConns[i] = postgresRunner.OpenSingleton()
				defer lockConns[i].Close()
			}
			otherLocks := lock.NewLockFactory(lockConns, metric.LogLockAcquired, metric.LogLockReleased)
			otherStore := db.NewCertStore(otherConn, otherLocks, logger)

			var otherClient, otherServer tls.Certificate
			var otherRoots *x509.CertPool
			var otherErr error
			var wg sync.WaitGroup
			wg.Go(func() {
				otherClient, otherServer, otherRoots, otherErr = otherStore.GetCerts()
			})
			client, server, roots, err := certStore.GetCerts()
			wg.Wait()

			Expect(err).NotTo(HaveOccurred())
			Expect(otherErr).NotTo(HaveOccurred())
			Expect(client.Leaf.NotAfter).To(BeTemporally(">", oldCA.NotAfter))
			Expect(server.Leaf.NotAfter).To(Equal(client.Leaf.NotAfter))
			Expect(otherClient.Certificate).To(Equal(client.Certificate))
			Expect(otherServer.Certificate).To(Equal(server.Certificate))
			Expect(otherRoots.Equal(roots)).To(BeTrue())
			Expect(storedExpirations()).To(HaveExactElements(oldCA.NotAfter, client.Leaf.NotAfter))
		})

		DescribeTable("selects both keys together and trusts both CAs", func(days int, switched bool) {
			newClient, newServer, newCA := insertCerts(45)
			oldClient, oldServer, oldCA := insertCerts(days)
			expectedPool := x509.NewCertPool()
			expectedPool.AddCert(oldCA)
			expectedPool.AddCert(newCA)

			client, server, pool, err := certStore.GetCerts()
			Expect(err).NotTo(HaveOccurred())
			Expect(pool.Equal(expectedPool)).To(BeTrue())
			if switched {
				Expect(client.Certificate).To(Equal(newClient.Certificate))
				Expect(server.Certificate).To(Equal(newServer.Certificate))
			} else {
				Expect(client.Certificate).To(Equal(oldClient.Certificate))
				Expect(server.Certificate).To(Equal(oldServer.Certificate))
			}
			Expect(storedExpirations()).To(HaveLen(2))
		},
			Entry("before the switch", 3, false),
			Entry("with two days remaining", 2, true),
			Entry("with one day remaining", 1, true),
		)

		It("switches immediately if the replacement is generated late", func() {
			_, _, ca := insertCerts(1)
			client, server, _, err := certStore.GetCerts()
			Expect(err).NotTo(HaveOccurred())
			Expect(client.Leaf.NotAfter).To(BeTemporally(">", ca.NotAfter))
			Expect(server.Leaf.NotAfter).To(Equal(client.Leaf.NotAfter))
			Expect(storedExpirations()).To(HaveExactElements(ca.NotAfter, client.Leaf.NotAfter))
		})

		It("returns no credentials when rotation fails", func() {
			insertCerts(4)
			locks := new(lockfakes.FakeLockFactory)
			lockErr := errors.New("failed to acquire rotation lock")
			locks.AcquireReturns(nil, false, lockErr)
			store := db.NewCertStore(dbConn, locks, logger)

			client, server, pool, err := store.GetCerts()
			Expect(err).To(MatchError(lockErr))
			_, lockID := locks.AcquireArgsForCall(0)
			Expect(lockID).To(Equal(lock.NewMTLSCertsLockID()))
			Expect(client).To(BeZero())
			Expect(server).To(BeZero())
			Expect(pool).To(BeNil())
		})
	})

	Describe("RotateCerts", func() {
		Context("when there are no existing certs", func() {
			It("stores new certs", func() {
				Expect(certStore.RotateCerts()).To(Succeed())
				Expect(storedExpirations()).To(HaveExactElements(BeTemporally(">", time.Now())))
			})
		})

		Context("when the existing cert is fresh", func() {
			It("doesn't generate new certs", func() {
				_, _, ca := insertCerts(30)

				Expect(certStore.RotateCerts()).To(Succeed())
				Expect(storedExpirations()).To(HaveExactElements(ca.NotAfter))
			})
		})

		Context("when the existing cert is expired", func() {
			It("stores new certs and keeps the expired cert until cleanup", func() {
				_, _, ca := insertCerts(-5)

				Expect(certStore.RotateCerts()).To(Succeed())
				Expect(storedExpirations()).To(HaveExactElements(ca.NotAfter, BeTemporally(">", time.Now())))
			})
		})
	})

	Describe("DeleteExpiredCerts", func() {
		Context("when there are no existing certs", func() {
			It("leaves the table empty", func() {
				Expect(certStore.DeleteExpiredCerts()).To(Succeed())
				Expect(storedExpirations()).To(BeEmpty())
			})
		})

		Context("when there is a non-expired cert", func() {
			It("doesn't delete the cert", func() {
				_, _, ca := insertCerts(30)

				Expect(certStore.DeleteExpiredCerts()).To(Succeed())
				Expect(storedExpirations()).To(HaveExactElements(ca.NotAfter))
			})
		})

		Context("when the existing cert is expired", func() {
			It("deletes the cert", func() {
				insertCerts(-5)

				Expect(certStore.DeleteExpiredCerts()).To(Succeed())
				Expect(storedExpirations()).To(BeEmpty())
			})
		})
	})
})
