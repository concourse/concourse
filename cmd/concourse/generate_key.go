package main

import (
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"

	"golang.org/x/crypto/ssh"
)

type GenerateKeyCommand struct {
	Type string `short:"t"  long:"type"  default:"rsa"  choice:"rsa"  choice:"ssh" choice:"mldsa44" choice:"mldsa65" choice:"mldsa87" description:"The type of key to generate. 'rsa' and 'ssh' both generate an RSA private key. 'mldsa##' generates a ML-DSA private and public key."`

	FilePath string `short:"f"  long:"filename"  required:"true"  description:"File path where the key shall be created. When generating ssh keys, the public key will be stored in a file with the same name but with '.pub' appended."`
	Bits     int    `short:"b"  long:"bits"      default:"4096"   description:"The number of bits in the key to create. Only valid for 'rsa' and 'ssh' key types."`
}

func (cmd *GenerateKeyCommand) Execute(args []string) error {
	switch cmd.Type {
	case "rsa", "ssh":
		key, err := rsa.GenerateKey(rand.Reader, cmd.Bits)
		if err != nil {
			return fmt.Errorf("failed to generate key: %w", err)
		}

		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return fmt.Errorf("failed to marshal key: %w", err)
		}

		privateKey := &pem.Block{
			Type:  "PRIVATE KEY",
			Bytes: der,
		}

		keyFile, err := os.Create(cmd.FilePath)
		if err != nil {
			return fmt.Errorf("failed to create key file: %w", err)
		}

		err = pem.Encode(keyFile, privateKey)
		if err != nil {
			return fmt.Errorf("failed to write key: %w", err)
		}

		err = keyFile.Close()
		if err != nil {
			return fmt.Errorf("failed to close key file: %w", err)
		}

		fmt.Println("wrote private key to", cmd.FilePath)

		if cmd.Type == "ssh" {
			pubFilePath := cmd.FilePath + ".pub"

			pubKeyFile, err := os.Create(pubFilePath)
			if err != nil {
				return fmt.Errorf("failed to create key file: %w", err)
			}

			sshPubKey, err := ssh.NewPublicKey(key.Public())
			if err != nil {
				return fmt.Errorf("failed to convert ssh public key: %w", err)
			}

			_, err = pubKeyFile.Write(ssh.MarshalAuthorizedKey(sshPubKey))
			if err != nil {
				return fmt.Errorf("failed to write public key: %w", err)
			}

			err = pubKeyFile.Close()
			if err != nil {
				return fmt.Errorf("failed to close key file: %w", err)
			}

			fmt.Println("wrote ssh public key to", pubFilePath)
		}

		return nil
	case "mldsa44":
		return cmd.generateMldsaKeyPair(mldsa.MLDSA44())
	case "mldsa65":
		return cmd.generateMldsaKeyPair(mldsa.MLDSA65())
	case "mldsa87":
		return cmd.generateMldsaKeyPair(mldsa.MLDSA87())
	default:
		return fmt.Errorf("unknown key type '%s'", cmd.Type)
	}
}

func (cmd *GenerateKeyCommand) generateMldsaKeyPair(params mldsa.Parameters) error {
	key, err := mldsa.GenerateKey(params)
	if err != nil {
		return fmt.Errorf("failed to generate key: %w", err)
	}

	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return fmt.Errorf("failed to marshal key: %w", err)
	}

	privateKey := pem.EncodeToMemory(&pem.Block{
		Type:  "PRIVATE KEY",
		Bytes: der,
	})

	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		return fmt.Errorf("failed to create signer: %w", err)
	}

	publicKey := ssh.MarshalAuthorizedKey(signer.PublicKey())

	err = os.WriteFile(cmd.FilePath, privateKey, 0600)
	if err != nil {
		return fmt.Errorf("failed to write private key to file: %w", err)
	}
	fmt.Println("wrote ML-DSA private key to", cmd.FilePath)

	err = os.WriteFile(cmd.FilePath+".pub", publicKey, 0644)
	if err != nil {
		return fmt.Errorf("failed to write public key to file: %w", err)
	}
	fmt.Println("wrote ML-DSA public key to", cmd.FilePath)

	return nil
}
