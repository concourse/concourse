package db_test

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"time"

	"github.com/concourse/concourse/v8/atc/db/encryption"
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
		Context("when there are no existing certs", func() {
			It("creates and returns new certs", func() {
				clients, servers, pool, err := certStore.GetCerts()
				Expect(err).NotTo(HaveOccurred())
				Expect(clients).To(HaveLen(1))
				Expect(servers).To(HaveLen(1))
				Expect(pool).NotTo(BeNil())

				client, err := x509.ParseCertificate(clients[0].Certificate[0])
				Expect(err).NotTo(HaveOccurred())
				server, err := x509.ParseCertificate(servers[0].Certificate[0])
				Expect(err).NotTo(HaveOccurred())
				_, err = client.Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
				Expect(err).NotTo(HaveOccurred())
				_, err = server.Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
				Expect(err).NotTo(HaveOccurred())
				Expect(storedExpirations()).To(HaveExactElements(client.NotAfter))
			})
		})

		Context("when two cert pairs are active during rotation", func() {
			It("returns matching client and server pairs from oldest to newest", func() {
				newClient, newServer, _ := insertCerts(45)
				oldClient, oldServer, _ := insertCerts(5)

				clients, servers, _, err := certStore.GetCerts()
				Expect(err).NotTo(HaveOccurred())
				Expect(clients).To(HaveLen(2))
				Expect(servers).To(HaveLen(2))
				Expect(clients[0].Certificate).To(Equal(oldClient.Certificate))
				Expect(servers[0].Certificate).To(Equal(oldServer.Certificate))
				Expect(clients[1].Certificate).To(Equal(newClient.Certificate))
				Expect(servers[1].Certificate).To(Equal(newServer.Certificate))
			})
		})

		Context("when there is a non-expired cert", func() {
			It("returns the stored certs and CA", func() {
				client, server, ca := insertCerts(30)
				expectedPool := x509.NewCertPool()
				expectedPool.AddCert(ca)

				clients, servers, pool, err := certStore.GetCerts()
				Expect(err).NotTo(HaveOccurred())
				Expect(clients).To(HaveLen(1))
				Expect(servers).To(HaveLen(1))
				Expect(clients[0].Certificate).To(Equal(client.Certificate))
				Expect(servers[0].Certificate).To(Equal(server.Certificate))
				Expect(pool.Equal(expectedPool)).To(BeTrue())
				Expect(storedExpirations()).To(HaveExactElements(ca.NotAfter))
			})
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
