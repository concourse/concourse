package encryption

import "encoding/json"

// EmbeddedColumn is the JSON stored in a column. A nil nonce means Data contains
// the original bytes.
type EmbeddedColumn struct {
	Data  []byte
	Nonce *string
}

func EncryptEmbeddedColumn(strategy Strategy, plaintext []byte) ([]byte, error) {
	data, nonce, err := strategy.Encrypt(plaintext)
	if err != nil {
		return nil, err
	}
	return json.Marshal(EmbeddedColumn{Data: []byte(data), Nonce: nonce})
}

func (f EmbeddedColumn) Decrypt(strategy Strategy) ([]byte, error) {
	return strategy.Decrypt(string(f.Data), f.Nonce)
}
