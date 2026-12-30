package main_test

import (
	"context"
	"crypto/x509"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"golang.org/x/crypto/ssh"
)

var _ = Describe("GetMTLSCerts", func() {
	DescribeTable("returns the cached first pair and all active CAs", func(team string, global bool) {
		tsaClient.Worker.Team = team
		tsaClient.PrivateKey = teamKey
		if global {
			tsaClient.PrivateKey = globalKey
		}

		for range 2 {
			client, server, roots, err := tsaClient.GetMTLSCerts(context.Background())
			Expect(err).NotTo(HaveOccurred())
			Expect(client.Certificate).To(Equal(mtlsClients[0].Certificate))
			Expect(client.PrivateKey).To(Equal(mtlsClients[0].PrivateKey))
			Expect(server.Certificate).To(Equal(mtlsServers[0].Certificate))
			Expect(server.PrivateKey).To(Equal(mtlsServers[0].PrivateKey))
			Expect(roots.Equal(mtlsRoots)).To(BeTrue())
			for i := range mtlsClients {
				_, err = mtlsClients[i].Leaf.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
				Expect(err).NotTo(HaveOccurred())
				_, err = mtlsServers[i].Leaf.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
				Expect(err).NotTo(HaveOccurred())
			}
		}
		Expect(atcServer.ReceivedRequests()).To(BeEmpty())
	},
		Entry("for a global worker with a global key", "", true),
		Entry("for a team worker with a global key", "some-team", true),
		Entry("for a team worker with its team's key", "some-team", false),
	)

	DescribeTable("rejects a team key", func(team string) {
		tsaClient.Worker.Team = team
		tsaClient.PrivateKey = teamKey

		client, server, roots, err := tsaClient.GetMTLSCerts(context.Background())
		Expect(err).To(BeAssignableToTypeOf(&ssh.ExitError{}))
		Expect(client).To(BeZero())
		Expect(server).To(BeZero())
		Expect(roots).To(BeNil())
		Expect(atcServer.ReceivedRequests()).To(BeEmpty())
	},
		Entry("for a global worker", ""),
		Entry("for another team's worker", "some-other-team"),
	)
})
