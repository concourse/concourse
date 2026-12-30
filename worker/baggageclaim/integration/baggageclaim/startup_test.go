package integration_test

import (
	"crypto/tls"
	"net/http"

	"github.com/concourse/concourse/v8/worker/baggageclaim/baggageclaimcmd"
	"github.com/jessevdk/go-flags"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Startup", func() {
	It("requires --volumes", func() {
		parser := flags.NewParser(&baggageclaimcmd.BaggageclaimCommand{}, flags.None)
		parser.NamespaceDelimiter = "-"

		_, err := parser.ParseArgs(nil)
		Expect(err).To(MatchError(MatchRegexp("the required flag `(--|/)volumes' was not specified")))
	})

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
