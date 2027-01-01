package integration_test

import (
	"crypto/tls"
	"net/http"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Startup", func() {
	It("rejects clients without a certificate", func() {
		runner := NewRunner("naive")
		runner.Start()

		_, server, roots := runner.workers.Store.Get()
		anonymous := &http.Client{Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: server.Leaf.DNSNames[0]},
		}}
		DeferCleanup(anonymous.CloseIdleConnections)

		resp, err := anonymous.Get(runner.URL() + "/volumes")
		if resp != nil {
			resp.Body.Close()
		}
		Expect(err).To(MatchError(ContainSubstring("certificate required")))
	})
})
