package api_test

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/concourse/concourse/v8/mtls"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("GET /api/v1/mtls", func() {
	getCerts := func() *http.Response {
		GinkgoHelper()
		response, err := client.Get(server.URL + "/api/v1/mtls")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(response.Body.Close)
		return response
	}

	It("rejects unauthenticated requests without reading credentials", func() {
		Expect(getCerts().StatusCode).To(Equal(http.StatusUnauthorized))
		Expect(dbCertStore.GetCertsCallCount()).To(BeZero())
	})

	It("forbids non-system users without reading credentials", func() {
		fakeAccess.IsAuthenticatedReturns(true)
		Expect(getCerts().StatusCode).To(Equal(http.StatusForbidden))
		Expect(dbCertStore.GetCertsCallCount()).To(BeZero())
	})

	Context("when authenticated as the system", func() {
		var (
			clients, servers []tls.Certificate
			roots            *x509.CertPool
			cas              []*x509.Certificate
		)

		addCerts := func() {
			GinkgoHelper()
			now := time.Now()
			clientCert, serverCert, ca, err := mtls.GenerateServerAndClientCerts(now.Add(-time.Minute), now.Add(time.Hour))
			Expect(err).NotTo(HaveOccurred())
			clients = append(clients, clientCert)
			servers = append(servers, serverCert)
			roots.AddCert(ca)
			cas = append(cas, ca)
		}

		BeforeEach(func() {
			fakeAccess.IsAuthenticatedReturns(true)
			fakeAccess.IsSystemReturns(true)
			clients, servers, cas = nil, nil, nil
			roots = x509.NewCertPool()
			addCerts()
		})

		type keyPair struct {
			Cert string `json:"cert"`
			Key  string `json:"key"`
		}

		checkPair := func(pair keyPair, expected tls.Certificate, pool *x509.CertPool, usage x509.ExtKeyUsage) {
			GinkgoHelper()
			key, rest := pem.Decode([]byte(pair.Key))
			Expect(key).NotTo(BeNil())
			Expect(rest).To(BeEmpty())
			Expect(key.Type).To(Equal("PRIVATE KEY"))
			_, err := x509.ParsePKCS8PrivateKey(key.Bytes)
			Expect(err).NotTo(HaveOccurred())

			cert, err := tls.X509KeyPair([]byte(pair.Cert), []byte(pair.Key))
			Expect(err).NotTo(HaveOccurred())
			Expect(cert.Certificate).To(Equal(expected.Certificate))
			_, err = cert.Leaf.Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{usage}})
			Expect(err).NotTo(HaveOccurred())
		}

		DescribeTable("returns usable credentials in store order", func(count int) {
			if count == 2 {
				addCerts()
			}
			dbCertStore.GetCertsReturns(clients, servers, roots, nil)

			response := getCerts()
			Expect(response.StatusCode).To(Equal(http.StatusOK))
			Expect(response.Header.Get("Content-Type")).To(Equal("application/json"))
			Expect(response.Header.Get("Cache-Control")).To(Equal("no-store"))

			var result struct {
				Clients []keyPair `json:"clients"`
				Servers []keyPair `json:"servers"`
				CACerts []string  `json:"ca_certs"`
			}
			Expect(json.NewDecoder(response.Body).Decode(&result)).To(Succeed())
			Expect(result.Clients).To(HaveLen(count))
			Expect(result.Servers).To(HaveLen(count))
			Expect(result.CACerts).To(HaveLen(count))

			pool := x509.NewCertPool()
			for i, ca := range result.CACerts {
				block, rest := pem.Decode([]byte(ca))
				Expect(block).NotTo(BeNil())
				Expect(rest).To(BeEmpty())
				Expect(block.Type).To(Equal("CERTIFICATE"))
				Expect(block.Bytes).To(Equal(cas[i].Raw))
				Expect(pool.AppendCertsFromPEM([]byte(ca))).To(BeTrue())
			}
			for i := range clients {
				checkPair(result.Clients[i], clients[i], pool, x509.ExtKeyUsageClientAuth)
				checkPair(result.Servers[i], servers[i], pool, x509.ExtKeyUsageServerAuth)
			}
		},
			Entry("with one active set", 1),
			Entry("during rotation", 2),
		)

		It("returns a shared CA only once", func() {
			dbCertStore.GetCertsReturns(append(clients, clients[0]), append(servers, servers[0]), roots, nil)
			response := getCerts()
			Expect(response.StatusCode).To(Equal(http.StatusOK))
			var result struct {
				CACerts []string `json:"ca_certs"`
			}
			Expect(json.NewDecoder(response.Body).Decode(&result)).To(Succeed())
			Expect(result.CACerts).To(HaveLen(1))
		})

		expectFailure := func() {
			GinkgoHelper()
			response := getCerts()
			Expect(response.StatusCode).To(Equal(http.StatusInternalServerError))
			body, err := io.ReadAll(response.Body)
			Expect(err).NotTo(HaveOccurred())
			Expect(body).To(BeEmpty())
		}

		It("returns no credentials when the store fails", func() {
			dbCertStore.GetCertsReturns(clients, servers, roots, errors.New("store failed"))
			expectFailure()
		})

		It("returns no credentials when the client cannot be verified", func() {
			dbCertStore.GetCertsReturns(clients, servers, x509.NewCertPool(), nil)
			expectFailure()
		})

		It("returns no partial credentials when the last key cannot be encoded", func() {
			addCerts()
			servers[1].PrivateKey = nil
			dbCertStore.GetCertsReturns(clients, servers, roots, nil)
			expectFailure()
		})
	})
})
