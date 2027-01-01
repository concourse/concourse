package tsa_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"sync"
	"time"

	"github.com/concourse/concourse/v8/mtls"
	"github.com/concourse/concourse/v8/tsa"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("MTLSCertCache", func() {
	var cache *tsa.MTLSCertCache

	BeforeEach(func() {
		cache = new(tsa.MTLSCertCache)
	})

	generate := func(count int) []byte {
		GinkgoHelper()
		var clients, servers []tls.Certificate
		roots := x509.NewCertPool()
		now := time.Now()
		for range count {
			client, server, ca, err := mtls.GenerateServerAndClientCerts(now.Add(-time.Minute), now.Add(time.Hour))
			Expect(err).NotTo(HaveOccurred())
			clients = append(clients, client)
			servers = append(servers, server)
			roots.AddCert(ca)
		}
		data, err := mtls.MarshalCerts(clients, servers, roots)
		Expect(err).NotTo(HaveOccurred())
		return data
	}

	readResponse := func() []byte {
		GinkgoHelper()
		var body bytes.Buffer
		Expect(cache.WriteResponse(&body)).To(Succeed())
		return body.Bytes()
	}

	It("returns an error before the first successful refresh", func() {
		Expect(cache.Update([]byte("invalid"))).To(HaveOccurred())
		var body bytes.Buffer
		Expect(cache.WriteResponse(&body)).To(HaveOccurred())
		Expect(body.Len()).To(BeZero())
	})

	It("sends only the first pair and all CAs during rotation", func() {
		data := generate(2)
		Expect(cache.Update(data)).To(Succeed())

		var expected mtls.CertResponse
		Expect(json.Unmarshal(data, &expected)).To(Succeed())
		expected.Clients = expected.Clients[:1]
		expected.Servers = expected.Servers[:1]
		body, err := json.Marshal(expected)
		Expect(err).NotTo(HaveOccurred())
		Expect(readResponse()).To(MatchJSON(body))

		clients, servers, roots, err := mtls.UnmarshalCerts(data)
		Expect(err).NotTo(HaveOccurred())
		client, server, pool := cache.Store().Get()
		Expect(client.Certificate).To(Equal(clients[0].Certificate))
		Expect(server.Certificate).To(Equal(servers[0].Certificate))
		Expect(pool.Equal(roots)).To(BeTrue())
	})

	It("refreshes existing transports' store and the worker response together", func() {
		first, second := generate(1), generate(1)
		Expect(cache.Update(first)).To(Succeed())
		store := cache.Store()
		Expect(readResponse()).To(MatchJSON(first))

		Expect(cache.Update(second)).To(Succeed())
		Expect(readResponse()).To(MatchJSON(second))
		clients, servers, roots, err := mtls.UnmarshalCerts(second)
		Expect(err).NotTo(HaveOccurred())
		client, server, pool := store.Get()
		Expect(client.Certificate).To(Equal(clients[0].Certificate))
		Expect(server.Certificate).To(Equal(servers[0].Certificate))
		Expect(pool.Equal(roots)).To(BeTrue())
	})

	It("keeps the last valid credentials if a later pair fails validation", func() {
		first := generate(1)
		Expect(cache.Update(first)).To(Succeed())
		client, server, roots := cache.Store().Get()

		var response mtls.CertResponse
		Expect(json.Unmarshal(generate(2), &response)).To(Succeed())
		response.Servers[1].Key = "invalid"
		invalid, err := json.Marshal(response)
		Expect(err).NotTo(HaveOccurred())
		Expect(cache.Update(invalid)).To(HaveOccurred())

		Expect(readResponse()).To(MatchJSON(first))
		gotClient, gotServer, gotRoots := cache.Store().Get()
		Expect(gotClient.Leaf).To(BeIdenticalTo(client.Leaf))
		Expect(gotServer.Leaf).To(BeIdenticalTo(server.Leaf))
		Expect(gotRoots).To(BeIdenticalTo(roots))
	})

	It("propagates errors writing the response", func() {
		Expect(cache.Update(generate(1))).To(Succeed())
		reader, writer := io.Pipe()
		Expect(reader.Close()).To(Succeed())
		Expect(cache.WriteResponse(writer)).To(MatchError(io.ErrClosedPipe))
	})

	It("serves complete responses during concurrent refreshes", func() {
		first, second := generate(1), generate(1)
		Expect(cache.Update(first)).To(Succeed())
		var group sync.WaitGroup
		group.Go(func() {
			defer GinkgoRecover()
			for range 10 {
				Expect(cache.Update(second)).To(Succeed())
				Expect(cache.Update(first)).To(Succeed())
			}
		})
		defer group.Wait()
		for range 100 {
			Expect(readResponse()).To(Or(Equal(first), Equal(second)))
		}
	})
})

var _ = Describe("Client.GetMTLSCerts", func() {
	It("returns no credentials when no gateway can be reached", func() {
		client := &tsa.Client{}
		clientCert, serverCert, roots, err := client.GetMTLSCerts(context.Background())
		Expect(err).To(MatchError(tsa.ErrAllGatewaysUnreachable))
		Expect(clientCert).To(BeZero())
		Expect(serverCert).To(BeZero())
		Expect(roots).To(BeNil())
	})
})
