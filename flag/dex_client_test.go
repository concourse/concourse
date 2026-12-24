package flag_test

import (
	"github.com/concourse/concourse/v8/flag"
	"github.com/jessevdk/go-flags"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("DexClient", func() {
	DescribeTable("UnmarshalFlag",
		func(value string, expected flag.DexClient) {
			var client flag.DexClient
			Expect(client.UnmarshalFlag(value)).To(Succeed())
			Expect(client).To(Equal(expected))
		},
		Entry("secret only", "some-secret",
			flag.DexClient{Secret: "some-secret"}),
		Entry("empty value", "",
			flag.DexClient{}),
		Entry("secret containing colons and no redirect URI", "abc:def:ghi",
			flag.DexClient{Secret: "abc:def:ghi"}),
		Entry("secret with https redirect URI", "some-secret:https://example.com/callback",
			flag.DexClient{Secret: "some-secret", RedirectURI: "https://example.com/callback"}),
		Entry("secret with http redirect URI", "some-secret:http://127.0.0.1:8080/callback",
			flag.DexClient{Secret: "some-secret", RedirectURI: "http://127.0.0.1:8080/callback"}),
		Entry("secret containing colons with redirect URI", "abc:def:https://example.com/callback",
			flag.DexClient{Secret: "abc:def", RedirectURI: "https://example.com/callback"}),
		Entry("redirect URI containing a port and query", "some-secret:https://example.com:8443/cb?x=y",
			flag.DexClient{Secret: "some-secret", RedirectURI: "https://example.com:8443/cb?x=y"}),
		Entry("redirect URI with uppercase scheme", "some-secret:HTTPS://example.com/callback",
			flag.DexClient{Secret: "some-secret", RedirectURI: "HTTPS://example.com/callback"}),
	)

	DescribeTable("UnmarshalFlag errors",
		func(value string, errSubstring string) {
			var client flag.DexClient
			err := client.UnmarshalFlag(value)
			Expect(err).To(MatchError(ContainSubstring(errSubstring)))
		},
		Entry("redirect URI without a host", "some-secret:https:///callback", "must include a host"),
		Entry("redirect URI with a fragment", "some-secret:https://example.com/callback#frag", "must not include a fragment"),
		Entry("redirect URI that does not parse", "some-secret:https://exa mple.com/callback", "invalid redirect URI"),
	)

	Describe("parsing as a map value with go-flags", func() {
		type opts struct {
			Clients map[string]flag.DexClient `long:"add-client"`
		}

		It("keys clients by ID and parses secret and redirect URI", func() {
			var o opts
			_, err := flags.ParseArgs(&o, []string{
				"--add-client", "plain:plain-secret",
				"--add-client", "mcp:mcp-secret:https://mcp.example.com/setup/callback",
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(o.Clients).To(Equal(map[string]flag.DexClient{
				"plain": {Secret: "plain-secret"},
				"mcp":   {Secret: "mcp-secret", RedirectURI: "https://mcp.example.com/setup/callback"},
			}))
		})

		It("surfaces redirect URI validation errors", func() {
			var o opts
			_, err := flags.ParseArgs(&o, []string{
				"--add-client", "mcp:mcp-secret:https://mcp.example.com/cb#frag",
			})
			Expect(err).To(MatchError(ContainSubstring("must not include a fragment")))
		})
	})
})
