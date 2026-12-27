package mtls_test

import (
	"crypto/x509"
	"errors"
	"net/http"
	"sync"
	"time"

	"code.cloudfoundry.org/clock/fakeclock"
	"github.com/concourse/concourse/v8/mtls"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Certificate refresh intervals", func() {
	var store *mtls.CertStore
	var clock *fakeclock.FakeClock

	BeforeEach(func() {
		store = newStore()
		clock = fakeclock.NewFakeClock(time.Now())
	})

	start := func(clientInterval, serverInterval time.Duration) (*http.Client, string) {
		config := mtls.NewServerTLSConfigWithClock(store, serverInterval, clock.Now)
		url := serveWithConfig(config, identifyPeer)
		transport := mtls.NewClientTransportWithClock(store, nil, clientInterval, clock.Now)
		return clientWithTransport(transport), url
	}

	It("uses the credentials from construction even when the store changes before first use", func() {
		original := mtls.NewCertStore()
		original.Set(store.Get())
		url := serveWithConfig(mtls.NewServerTLSConfig(store, time.Hour), identifyPeer)
		client := clientWithTransport(mtls.NewClientTransport(store, nil, time.Hour))
		store.Set(newStore().Get())
		checkPeers(client, url, original)
	})

	It("keeps both identities until the interval expires and then uses the latest update", func() {
		client, url := start(time.Minute, time.Minute)
		original := mtls.NewCertStore()
		original.Set(store.Get())
		store.Set(newStore().Get())

		clock.Increment(time.Minute - time.Nanosecond)
		address := checkPeers(client, url, original)
		store.Set(newStore().Get())

		clock.Increment(time.Nanosecond)
		Expect(checkPeers(client, url, store)).NotTo(Equal(address))
	})

	It("starts a new interval after an unchanged check without replacing the connection pool", func() {
		client, url := start(time.Minute, time.Minute)
		original := mtls.NewCertStore()
		original.Set(store.Get())
		address := checkPeers(client, url, original)
		clock.Increment(90 * time.Second)
		Expect(checkPeers(client, url, original)).To(Equal(address))

		store.Set(newStore().Get())
		clock.Increment(30 * time.Second)
		Expect(checkPeers(client, url, original)).To(Equal(address))
		clock.Increment(30 * time.Second)
		checkPeers(client, url, store)
	})

	It("lets the client and server check the same store at different intervals", func() {
		client, url := start(time.Minute, 2*time.Minute)
		checkPeers(client, url, store)
		store.Set(newStore().Get())

		clock.Increment(time.Minute)
		_, err := client.Get(url)
		_, unknownCA := errors.AsType[x509.UnknownAuthorityError](err)
		Expect(unknownCA).To(BeTrue(), "expected different client and server CAs, got %v", err)

		clock.Increment(time.Minute)
		checkPeers(client, url, store)
	})

	It("does not consume a due refresh when closing idle connections", func() {
		client, url := start(time.Minute, time.Minute)
		checkPeers(client, url, store)
		clock.Increment(time.Minute)
		client.CloseIdleConnections()
		store.Set(newStore().Get())
		checkPeers(client, url, store)
	})

	It("uses the refreshed credentials for concurrent requests at expiry", func() {
		client, url := start(time.Minute, time.Minute)
		checkPeers(client, url, store)
		store.Set(newStore().Get())
		clock.Increment(time.Minute)

		var group sync.WaitGroup
		for range 8 {
			group.Go(func() {
				defer GinkgoRecover()
				checkPeers(client, url, store)
			})
		}
		group.Wait()
	})

	It("checks on every request and handshake for negative intervals", func() {
		client, url := start(-time.Second, -time.Second)
		checkPeers(client, url, store)
		store.Set(newStore().Get())
		checkPeers(client, url, store)
	})
})
