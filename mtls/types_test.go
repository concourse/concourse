package mtls_test

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"

	"github.com/concourse/concourse/v8/mtls"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("mTLS certificate serialization", func() {
	var (
		clients, servers []tls.Certificate
		roots            *x509.CertPool
		ca               *x509.Certificate
	)

	BeforeEach(func() {
		client, server, root := newCerts()
		clients = []tls.Certificate{client}
		servers = []tls.Certificate{server}
		ca = root
		roots = x509.NewCertPool()
		roots.AddCert(ca)
	})

	marshal := func() []byte {
		GinkgoHelper()
		data, err := mtls.MarshalCerts(clients, servers, roots)
		Expect(err).NotTo(HaveOccurred())
		return data
	}

	Describe("MarshalCerts", func() {
		It("encodes certificates and PKCS#8 private keys as PEM in the API response", func() {
			encode := func(kind string, der []byte) string {
				return string(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}))
			}
			pair := func(cert tls.Certificate) map[string]string {
				GinkgoHelper()
				key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
				Expect(err).NotTo(HaveOccurred())
				return map[string]string{
					"cert": encode("CERTIFICATE", cert.Certificate[0]),
					"key":  encode("PRIVATE KEY", key),
				}
			}

			expected, err := json.Marshal(map[string]any{
				"clients":  []map[string]string{pair(clients[0])},
				"servers":  []map[string]string{pair(servers[0])},
				"ca_certs": []string{encode("CERTIFICATE", ca.Raw)},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(marshal()).To(MatchJSON(expected))
		})

		It("includes a shared CA only once while retaining both pairs", func() {
			clients = append(clients, clients[0])
			servers = append(servers, servers[0])

			var response mtls.CertResponse
			Expect(json.Unmarshal(marshal(), &response)).To(Succeed())
			Expect(response.Clients).To(HaveLen(2))
			Expect(response.Servers).To(HaveLen(2))
			Expect(response.CACerts).To(HaveLen(1))
		})

		DescribeTable("rejects invalid credentials", func(invalidate func()) {
			invalidate()
			data, err := mtls.MarshalCerts(clients, servers, roots)
			Expect(err).To(HaveOccurred())
			Expect(data).To(BeNil())
		},
			Entry("empty set", func() { clients, servers = nil, nil }),
			Entry("unequal pair counts", func() { servers = nil }),
			Entry("nil roots", func() { roots = nil }),
			Entry("missing certificate", func() { clients[0].Certificate = nil }),
			Entry("malformed certificate", func() { clients[0].Certificate[0] = []byte("invalid") }),
			Entry("untrusted certificate", func() { roots = x509.NewCertPool() }),
			Entry("server used as client", func() { clients[0] = servers[0] }),
			Entry("client used as server", func() { servers[0] = clients[0] }),
			Entry("unsupported private key", func() { clients[0].PrivateKey = struct{}{} }),
		)
	})

	Describe("UnmarshalCerts", func() {
		checkPairs := func(got, want []tls.Certificate, pool *x509.CertPool, usage x509.ExtKeyUsage) {
			GinkgoHelper()
			Expect(got).To(HaveLen(len(want)))
			for i, cert := range got {
				Expect(cert.Certificate).To(Equal(want[i].Certificate))
				Expect(cert.PrivateKey).To(Equal(want[i].PrivateKey))
				_, err := cert.Leaf.Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{usage}})
				Expect(err).NotTo(HaveOccurred())
			}
		}

		DescribeTable("round trips all identities in order and restores their trust pool", func(count int) {
			for len(clients) < count {
				client, server, root := newCerts()
				clients = append(clients, client)
				servers = append(servers, server)
				roots.AddCert(root)
			}

			gotClients, gotServers, pool, err := mtls.UnmarshalCerts(marshal())
			Expect(err).NotTo(HaveOccurred())
			Expect(pool.Equal(roots)).To(BeTrue())
			checkPairs(gotClients, clients, pool, x509.ExtKeyUsageClientAuth)
			checkPairs(gotServers, servers, pool, x509.ExtKeyUsageServerAuth)
		},
			Entry("with one active set", 1),
			Entry("during rotation", 2),
		)

		expectFailure := func(data []byte, message string) {
			GinkgoHelper()
			gotClients, gotServers, pool, err := mtls.UnmarshalCerts(data)
			Expect(err).To(MatchError(ContainSubstring(message)))
			Expect(gotClients).To(BeNil())
			Expect(gotServers).To(BeNil())
			Expect(pool).To(BeNil())
		}

		It("rejects malformed JSON", func() {
			expectFailure([]byte("{"), "decode mTLS certificates")
		})

		DescribeTable("rejects invalid responses without returning partial credentials", func(invalidate func(*mtls.CertResponse), message string) {
			var response mtls.CertResponse
			Expect(json.Unmarshal(marshal(), &response)).To(Succeed())
			invalidate(&response)
			data, err := json.Marshal(response)
			Expect(err).NotTo(HaveOccurred())
			expectFailure(data, message)
		},
			Entry("empty pairs", func(r *mtls.CertResponse) {
				r.Clients, r.Servers = nil, nil
			}, "incomplete mTLS certificate set"),
			Entry("unequal pair counts", func(r *mtls.CertResponse) {
				r.Servers = nil
			}, "incomplete mTLS certificate set"),
			Entry("missing CAs", func(r *mtls.CertResponse) {
				r.CACerts = nil
			}, "incomplete mTLS certificate set"),
			Entry("invalid second CA", func(r *mtls.CertResponse) {
				r.CACerts = append(r.CACerts, "invalid")
			}, "invalid mTLS CA certificate at index 1"),
			Entry("malformed client certificate", func(r *mtls.CertResponse) {
				r.Clients[0].Cert = "invalid"
			}, "parse mTLS client key pair at index 0"),
			Entry("malformed server key", func(r *mtls.CertResponse) {
				r.Servers[0].Key = "invalid"
			}, "parse mTLS server key pair at index 0"),
			Entry("mismatched key in a later pair", func(r *mtls.CertResponse) {
				r.Clients = append(r.Clients, r.Clients[0])
				r.Servers = append(r.Servers, r.Servers[0])
				r.Servers[1].Key = r.Clients[1].Key
			}, "parse mTLS server key pair at index 1"),
		)
	})
})
