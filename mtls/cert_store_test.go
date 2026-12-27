package mtls_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("CertStore", func() {
	It("rejects a nil pool without replacing the published credentials", func() {
		store := newStore()
		client, server, roots := store.Get()
		nextClient, nextServer, _ := newCerts()
		Expect(func() {
			store.Set(nextClient, nextServer, nil)
		}).To(PanicWith("mtls: root pool must not be nil"))

		currentClient, currentServer, currentRoots := store.Get()
		Expect(currentClient.Leaf).To(BeIdenticalTo(client.Leaf))
		Expect(currentServer.Leaf).To(BeIdenticalTo(server.Leaf))
		Expect(currentRoots).To(BeIdenticalTo(roots))
	})

	It("publishes the client, server and root pool together during concurrent updates", func() {
		store := newStore()
		clientA, serverA, rootsA := store.Get()
		clientB, serverB, rootsB := newStore().Get()

		done := make(chan struct{})
		go func() {
			defer close(done)
			for range 500 {
				store.Set(clientB, serverB, rootsB)
				store.Set(clientA, serverA, rootsA)
			}
			store.Set(clientB, serverB, rootsB)
		}()

		for range 1000 {
			client, server, roots := store.Get()
			if roots == rootsA {
				Expect(client.Leaf).To(BeIdenticalTo(clientA.Leaf))
				Expect(server.Leaf).To(BeIdenticalTo(serverA.Leaf))
			} else {
				Expect(roots).To(BeIdenticalTo(rootsB))
				Expect(client.Leaf).To(BeIdenticalTo(clientB.Leaf))
				Expect(server.Leaf).To(BeIdenticalTo(serverB.Leaf))
			}
		}
		<-done
		client, server, roots := store.Get()
		Expect(client.Leaf).To(BeIdenticalTo(clientB.Leaf))
		Expect(server.Leaf).To(BeIdenticalTo(serverB.Leaf))
		Expect(roots).To(BeIdenticalTo(rootsB))
	})
})
