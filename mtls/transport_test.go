package mtls_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/concourse/concourse/v8/mtls"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type trackedConn struct {
	net.Conn
	closed chan struct{}
}

func (c *trackedConn) Close() error {
	err := c.Conn.Close()
	select {
	case c.closed <- struct{}{}:
	default:
	}
	return err
}

func serve(store *mtls.CertStore, handler http.HandlerFunc) string {
	GinkgoHelper()
	return serveWithConfig(mtls.NewServerTLSConfig(store, 0), handler)
}

func serveWithConfig(config *tls.Config, handler http.HandlerFunc) string {
	GinkgoHelper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	Expect(err).NotTo(HaveOccurred())

	server := &http.Server{
		TLSConfig: config,
		Handler:   handler,
		ErrorLog:  log.New(GinkgoWriter, "", 0),
	}
	done := make(chan error, 1)
	go func() {
		done <- server.ServeTLS(listener, "", "")
	}()
	DeferCleanup(func() {
		Expect(server.Close()).To(Succeed())
		Expect(<-done).To(MatchError(http.ErrServerClosed))
	})
	return "https://" + listener.Addr().String()
}

func newClient(store *mtls.CertStore, base *http.Transport) *http.Client {
	return clientWithTransport(mtls.NewClientTransport(store, base, 0))
}

func clientWithTransport(transport *mtls.Transport) *http.Client {
	client := &http.Client{
		Transport: transport,
		Timeout:   5 * time.Second,
	}
	DeferCleanup(client.CloseIdleConnections)
	return client
}

func identifyPeer(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Client-Serial", r.TLS.PeerCertificates[0].SerialNumber.String())
	w.Header().Set("Client-Address", r.RemoteAddr)
	w.WriteHeader(http.StatusNoContent)
}

// Check both identities on the wire and return the connection's remote address.
func checkPeers(client *http.Client, url string, store *mtls.CertStore) string {
	GinkgoHelper()
	response, err := client.Get(url)
	Expect(err).NotTo(HaveOccurred())
	defer response.Body.Close()
	Expect(response.StatusCode).To(Equal(http.StatusNoContent))
	clientCert, serverCert, _ := store.Get()
	Expect(response.Header.Get("Client-Serial")).To(Equal(clientCert.Leaf.SerialNumber.String()))
	Expect(response.TLS.PeerCertificates[0].Equal(serverCert.Leaf)).To(BeTrue())
	return response.Header.Get("Client-Address")
}

var _ = Describe("Mutual TLS", func() {
	var store *mtls.CertStore

	BeforeEach(func() {
		store = newStore()
	})

	It("reuses connections until rotation and updates every client sharing the store", func() {
		url := serve(store, identifyPeer)
		first := newClient(store, nil)
		second := newClient(store, nil)
		address := checkPeers(first, url, store)
		Expect(checkPeers(first, url, store)).To(Equal(address))
		checkPeers(second, url, store)

		store.Set(newStore().Get())
		Expect(checkPeers(first, url, store)).NotTo(Equal(address))
		checkPeers(second, url, store)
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
