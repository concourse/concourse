package atc

import (
	"crypto/tls"
	"slices"

	"golang.org/x/crypto/ssh"
)

func DefaultTLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS12,

		CurvePreferences: nil, // use the defaults preferred by go, which include post-quantum key exchange

		// Security team recommends a very restricted set of cipher suites
		CipherSuites: []uint16{
			tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
			tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305,
			tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
		},

		PreferServerCipherSuites: true,
		NextProtos:               []string{"h2"},
	}
}

// Returns the an SSH config excluding any algorithms that are generally
// considered less secure.
func DefaultSSHConfig() ssh.Config {
	supportedAlgos := ssh.SupportedAlgorithms()
	return ssh.Config{
		Ciphers: supportedAlgos.Ciphers,
		MACs: remove(supportedAlgos.MACs,
			ssh.HMACSHA1,
		),
		KeyExchanges: remove(supportedAlgos.KeyExchanges,
			ssh.KeyExchangeDH14SHA256,
			ssh.KeyExchangeDH16SHA512,
			ssh.KeyExchangeDHGEXSHA256,
		),
	}
}

func remove[T comparable](items []T, remove ...T) []T {
	return slices.DeleteFunc(items, func(item T) bool {
		return slices.Contains(remove, item)
	})
}
