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
		Expect(dbCertStore.GetCertsWithCAsCallCount()).To(BeZero())
	})

	It("forbids non-system users without reading credentials", func() {
		fakeAccess.IsAuthenticatedReturns(true)
		Expect(getCerts().StatusCode).To(Equal(http.StatusForbidden))
		Expect(dbCertStore.GetCertsWithCAsCallCount()).To(BeZero())
	})

	Context("when authenticated as the system", func() {
		var (
			clientCert, serverCert tls.Certificate
			cas                    []*x509.Certificate
		)

		BeforeEach(func() {
			fakeAccess.IsAuthenticatedReturns(true)
			fakeAccess.IsSystemReturns(true)
			now := time.Now()
			var ca *x509.Certificate
			var err error
			clientCert, serverCert, ca, err = mtls.GenerateServerAndClientCerts(now.Add(-time.Minute), now.Add(time.Hour))
			Expect(err).NotTo(HaveOccurred())
			cas = []*x509.Certificate{ca}
		})

		checkPair := func(pair mtls.KeyPair, expected tls.Certificate, pool *x509.CertPool, usage x509.ExtKeyUsage) {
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

		DescribeTable("returns the selected credentials and all active CAs", func(count int) {
			if count == 2 {
				now := time.Now()
				_, _, oldCA, err := mtls.GenerateServerAndClientCerts(now.Add(-time.Minute), now.Add(time.Hour))
				Expect(err).NotTo(HaveOccurred())
				cas = append([]*x509.Certificate{oldCA}, cas...)
			}
			dbCertStore.GetCertsWithCAsReturns(clientCert, serverCert, cas, nil)

			response := getCerts()
			Expect(response.StatusCode).To(Equal(http.StatusOK))
			Expect(response.Header.Get("Content-Type")).To(Equal("application/json"))
			Expect(response.Header.Get("Cache-Control")).To(Equal("no-store"))

			result := mtls.CertResponse{}
			Expect(json.NewDecoder(response.Body).Decode(&result)).To(Succeed())
			Expect(result.Clients).To(HaveLen(1))
			Expect(result.Servers).To(HaveLen(1))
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
			checkPair(result.Clients[0], clientCert, pool, x509.ExtKeyUsageClientAuth)
			checkPair(result.Servers[0], serverCert, pool, x509.ExtKeyUsageServerAuth)
		},
			Entry("with one active set", 1),
			Entry("during rotation", 2),
		)

		It("returns a shared CA only once", func() {
			dbCertStore.GetCertsWithCAsReturns(clientCert, serverCert, append(cas, cas[0]), nil)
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
			dbCertStore.GetCertsWithCAsReturns(clientCert, serverCert, cas, errors.New("store failed"))
			expectFailure()
		})

		It("returns no credentials when the client cannot be verified", func() {
			dbCertStore.GetCertsWithCAsReturns(clientCert, serverCert, nil, nil)
			expectFailure()
		})

		It("returns no partial credentials when the server key cannot be encoded", func() {
			serverCert.PrivateKey = nil
			dbCertStore.GetCertsWithCAsReturns(clientCert, serverCert, cas, nil)
			expectFailure()
		})
	})
})
