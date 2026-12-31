package mtls_test

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	"code.cloudfoundry.org/clock/fakeclock"
	"github.com/concourse/concourse/v8/mtls"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("ClientDialer", func() {
	var store *mtls.CertStore
	var addr string

	BeforeEach(func() {
		store = newStore()
		config := mtls.NewServerTLSConfig(store, 0)
		config.NextProtos = []string{"http/1.1"}
		addr = strings.TrimPrefix(serveWithConfig(config, identifyPeer), "https://")
	})

	check := func(conn net.Conn, expected *mtls.CertStore) {
		GinkgoHelper()
		defer conn.Close()
		Expect(conn.SetDeadline(time.Now().Add(5 * time.Second))).To(Succeed())
		state := conn.(*tls.Conn).ConnectionState()
		client, server, _ := expected.Get()
		Expect(state.NegotiatedProtocol).To(Equal("http/1.1"))
		Expect(state.PeerCertificates[0].Equal(server.Leaf)).To(BeTrue())
		_, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: worker\r\n\r\n")
		Expect(err).NotTo(HaveOccurred())
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		Expect(resp.Header.Get("Client-Serial")).To(Equal(client.Leaf.SerialNumber.String()))
	}

	It("refreshes credentials on concurrent dials without disrupting active connections", func() {
		clock := fakeclock.NewFakeClock(time.Now())
		dialer := mtls.NewClientDialerWithClock(store, time.Hour, clock.Now)
		previous := mtls.NewCertStore()
		previous.Set(store.Get())
		active, err := dialer.Dial("tcp", addr)
		Expect(err).NotTo(HaveOccurred())
		defer active.Close()

		store.Set(newStore().Get())
		_, err = dialer.Dial("tcp", addr)
		_, unknown := errors.AsType[x509.UnknownAuthorityError](err)
		Expect(unknown).To(BeTrue())

		clock.Increment(time.Hour)
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				defer GinkgoRecover()
				conn, err := dialer.Dial("tcp", addr)
				Expect(err).NotTo(HaveOccurred())
				check(conn, store)
			})
		}
		wg.Wait()
		check(active, previous)
	})

	It("checks the server identity even with a trusted certificate", func() {
		server := httptest.NewTLSServer(http.NotFoundHandler())
		defer server.Close()
		client, cert, roots := store.Get()
		trusted := roots.Clone()
		trusted.AddCert(server.Certificate())
		store.Set(client, cert, trusted)
		_, err := mtls.NewClientDialer(store, nil, 0).Dial("tcp", server.Listener.Addr().String())
		_, mismatch := errors.AsType[x509.HostnameError](err)
		Expect(mismatch).To(BeTrue(), "expected a hostname error, got %v", err)
	})
})
