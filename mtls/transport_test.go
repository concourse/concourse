package mtls_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/concourse/concourse/v8/mtls"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Mutual TLS", func() {
	var store *mtls.CertStore

	BeforeEach(func() {
		store = newStore()
	})

	DescribeTable("sets the TLS handshake timeout and retains it across rotation",
		func(base *http.Transport, expected time.Duration) {
			original := base
			if original == nil {
				original = http.DefaultTransport.(*http.Transport)
			}
			originalTimeout := original.TLSHandshakeTimeout

			transport := mtls.NewClientTransport(store, base)
			Expect(transport.TLSHandshakeTimeout()).To(Equal(expected))

			store.Set(newStore().Get())
			Expect(transport.TLSHandshakeTimeout()).To(Equal(expected))
			Expect(original.TLSHandshakeTimeout).To(Equal(originalTimeout))
		},
		Entry("with no base", nil, 30*time.Second),
		Entry("with a zero timeout", &http.Transport{}, 30*time.Second),
		Entry("with a custom timeout", &http.Transport{TLSHandshakeTimeout: 7 * time.Second}, 7*time.Second),
	)

	It("rejects redirects to plaintext HTTP", func() {
		url := serve(store, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://"+r.Host+"/plaintext", http.StatusFound)
		})
		_, err := newClient(store, nil).Get(url)
		Expect(err).To(MatchError(ContainSubstring("mTLS requires HTTPS")))
	})

	It("uses credentials published after construction on the first handshake", func() {
		url := serve(store, identifyPeer)
		client := newClient(store, nil)
		store.Set(newStore().Get())
		checkPeers(client, url, store)
	})

	It("reuses connections until rotation and updates every client sharing the store", func() {
		url := serve(store, identifyPeer)
		first := newClient(store, nil)
		second := newClient(store, nil)
		address1 := checkPeers(first, url, store)
		address2 := checkPeers(second, url, store)
		Expect(checkPeers(first, url, store)).To(Equal(address1))
		Expect(checkPeers(second, url, store)).To(Equal(address2))

		store.Set(newStore().Get())
		Expect(checkPeers(first, url, store)).NotTo(Equal(address1))
		Expect(checkPeers(second, url, store)).NotTo(Equal(address2))
	})

	It("forwards CloseIdleConnections to the current transport", func() {
		url := serve(store, identifyPeer)
		client := newClient(store, nil)
		address := checkPeers(client, url, store)
		client.CloseIdleConnections()
		Expect(checkPeers(client, url, store)).NotTo(Equal(address))
	})

	It("closes the old idle connection when the next request picks up a rotation", func() {
		url := serve(store, identifyPeer)
		closed := make(chan struct{}, 1)
		client := newClient(store, &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
				if err != nil {
					return nil, err
				}
				return &trackedConn{Conn: conn, closed: closed}, nil
			},
		})
		checkPeers(client, url, store)
		Expect(closed).NotTo(Receive())
		store.Set(newStore().Get())
		checkPeers(client, url, store)
		Eventually(closed).Should(Receive())
	})

	It("preserves transport settings across rotation without modifying the caller's TLS config", func() {
		url := serve(store, identifyPeer)
		base := &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{ServerName: "original"}}
		client := newClient(store, base)
		checkPeers(client, url, store)
		store.Set(newStore().Get())
		address := checkPeers(client, url, store)
		Expect(checkPeers(client, url, store)).NotTo(Equal(address))
		Expect(base.TLSClientConfig.ServerName).To(Equal("original"))
		Expect(base.TLSClientConfig.Certificates).To(BeEmpty())
		Expect(base.TLSClientConfig.RootCAs).To(BeNil())
	})

	It("accepts servers signed by either trusted CA until their CA is removed", func() {
		clientA, serverA, rootsA := store.Get()
		_, serverB, caB := newCerts()
		both := rootsA.Clone()
		both.AddCert(caB)

		store.Set(clientA, serverA, both)
		url := serve(store, identifyPeer)
		client := newClient(store, nil)
		checkPeers(client, url, store)

		By("rotate the servers cert")
		store.Set(clientA, serverB, both)
		checkPeers(client, url, store)

		store.Set(clientA, serverB, rootsA)
		_, err := client.Get(url)
		_, unknownCA := errors.AsType[x509.UnknownAuthorityError](err)
		Expect(unknownCA).To(BeTrue(), "expected an unknown CA error, got %v", err)
	})

	It("accepts clients signed by either trusted CA until their CA is removed", func() {
		clientA, serverA, rootsA := store.Get()
		clientB, _, caB := newCerts()
		both := rootsA.Clone()
		both.AddCert(caB)

		store.Set(clientA, serverA, both)
		url := serve(store, identifyPeer)
		client := newClient(store, nil)
		checkPeers(client, url, store)

		By("rotate the clients cert")
		store.Set(clientB, serverA, both)
		checkPeers(client, url, store)

		store.Set(clientB, serverA, rootsA)
		_, err := client.Get(url)
		Expect(err).To(HaveOccurred())
	})

	It("stops trusting the previous server CA after a client update", func() {
		serverStore := mtls.NewCertStore()
		serverStore.Set(store.Get())
		url := serve(serverStore, identifyPeer)
		client := newClient(store, nil)
		checkPeers(client, url, store)

		store.Set(newStore().Get())
		_, err := client.Get(url)
		_, unknownCA := errors.AsType[x509.UnknownAuthorityError](err)
		Expect(unknownCA).To(BeTrue(), "expected an unknown CA error, got %v", err)
	})

	It("rejects a missing client certificate and a client signed by the previous CA", func() {
		url := serve(store, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})
		oldClient, _, _ := store.Get()
		store.Set(newStore().Get())
		_, server, roots := store.Get()
		for _, certs := range [][]tls.Certificate{nil, {oldClient}} {
			// Trust the new server independently of the client credentials.
			client := &http.Client{
				Transport: &http.Transport{TLSClientConfig: &tls.Config{
					RootCAs: roots, ServerName: server.Leaf.DNSNames[0], Certificates: certs,
				}},
				Timeout: 5 * time.Second,
			}
			DeferCleanup(client.CloseIdleConnections)
			_, err := client.Get(url)
			Expect(err).To(HaveOccurred())
		}
	})

	It("lets an active response finish while a new request uses the rotated credentials", func() {
		release := make(chan struct{})
		url := serve(store, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/stream" {
				w.(http.Flusher).Flush()
				<-release
				io.WriteString(w, "done")
				return
			}
			identifyPeer(w, r)
		})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		client := newClient(store, nil)
		response, err := client.Get(url + "/stream")
		Expect(err).NotTo(HaveOccurred())
		defer response.Body.Close()

		store.Set(newStore().Get())
		checkPeers(client, url, store)
		unblock()
		body, err := io.ReadAll(response.Body)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(body)).To(Equal("done"))
	})

	It("handles concurrent requests and updates", func() {
		url := serve(store, identifyPeer)
		client := newClient(store, nil)
		var group sync.WaitGroup
		for range 4 {
			group.Go(func() {
				defer GinkgoRecover()
				for range 5 {
					// Republish the same credentials so a rotation mid-handshake
					// cannot cause a legitimate CA mismatch.
					store.Set(store.Get())
					checkPeers(client, url, store)
				}
			})
		}
		group.Wait()
	})
})
