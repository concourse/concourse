package flag

import (
	"crypto/mldsa"
	"crypto/rsa"
	"fmt"
	"os"
	"strings"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/ssh"
)

type PrivateKey struct {
	// These fields are only exported for tests. Use PrivateKey() instead.
	RSA   *rsa.PrivateKey
	MLDSA *mldsa.PrivateKey
}

func (pk *PrivateKey) UnmarshalFlag(path string) error {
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
			key, err = jwt.ParseRSAPrivateKeyFromPEM(keyBlob)
			if err != nil {
				return err
			}
		} else {
			return err
		}
	}

	switch k := key.(type) {
	case *rsa.PrivateKey:
		pk.RSA = k
	case *mldsa.PrivateKey:
		pk.MLDSA = k
	default:
		return fmt.Errorf("unsupported private key type. Must be RSA or ML-DSA.")
	}

	return nil
}

// Returns the parsed key, either RSA or ML-DSA
func (pk *PrivateKey) Key() any {
	if pk.RSA != nil {
		return pk.RSA
	}
	if pk.MLDSA != nil {
		return pk.MLDSA
	}

	return nil
}
