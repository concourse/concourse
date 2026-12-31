package mtls_test

import (
	"crypto/tls"
	"crypto/x509"
	"log"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/concourse/concourse/v8/mtls"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestMTLS(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "mTLS Suite")
}

func newStore() *mtls.CertStore {
	GinkgoHelper()
	client, server, ca := newCerts()
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	cs := mtls.NewCertStore()
	cs.Set(client, server, roots)
	return cs
}

func newCerts() (tls.Certificate, tls.Certificate, *x509.Certificate) {
	GinkgoHelper()
	now := time.Now()
	client, server, ca, err := mtls.GenerateServerAndClientCerts(now.Add(-time.Minute), now.Add(time.Hour))
	Expect(err).NotTo(HaveOccurred())
	return client, server, ca
}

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
