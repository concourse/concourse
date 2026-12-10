package tsacmd_test

import (
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"testing"

	"github.com/concourse/concourse/v8/tsa/tsacmd"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"golang.org/x/crypto/ssh"
)

func TestCmd(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "TSA Cmd Suite")
}

var _ = Describe("TSA host signer", func() {
	It("allows only SHA-2 signatures for RSA keys", func() {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		Expect(err).NotTo(HaveOccurred())

		signer, err := tsacmd.NewHostSigner(key)
		Expect(err).NotTo(HaveOccurred())
		Expect(signer.Algorithms()).To(Equal([]string{ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSASHA512}))
	})

	DescribeTable("allows only the matching ML-DSA algorithm",
		func(params mldsa.Parameters, algorithm string) {
			key, err := mldsa.GenerateKey(params)
			Expect(err).NotTo(HaveOccurred())

			signer, err := tsacmd.NewHostSigner(key)
			Expect(err).NotTo(HaveOccurred())
			Expect(signer.Algorithms()).To(Equal([]string{algorithm}))
		},
		Entry("ML-DSA-44", mldsa.MLDSA44(), ssh.KeyAlgoMLDSA44),
		Entry("ML-DSA-65", mldsa.MLDSA65(), ssh.KeyAlgoMLDSA65),
		Entry("ML-DSA-87", mldsa.MLDSA87(), ssh.KeyAlgoMLDSA87),
	)

	It("rejects Ed25519 keys outside the allowlist", func() {
		_, key, err := ed25519.GenerateKey(rand.Reader)
		Expect(err).NotTo(HaveOccurred())

		_, err = tsacmd.NewHostSigner(key)
		Expect(err).To(MatchError(`host key type "ssh-ed25519" has no allowed signing algorithms`))
	})
})
