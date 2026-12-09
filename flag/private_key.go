package flag

import (
	"crypto/rsa"
	"crypto/x509"
	"fmt"
	"os"
	"strings"

	"golang.org/x/crypto/ssh"
)

type PrivateKey struct {
	*rsa.PrivateKey
}

func (f *PrivateKey) UnmarshalFlag(path string) error {
	keyBlob, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("failed to read private key file (%s): %s", path, err)
	}

	var key any
	key, err = ssh.ParseRawPrivateKey(keyBlob)
	if err != nil {
		// fallback support for the incorrectly formatted RSA keys we used to
		// generate prior to v8.4.0
		if strings.Contains(err.Error(), "use ParsePKCS1PrivateKey") {
			key, err = x509.ParsePKCS1PrivateKey(keyBlob)
			if err != nil {
				return err
			}
		} else {
			return err
		}
	}

	f.PrivateKey = key

	return nil
}
