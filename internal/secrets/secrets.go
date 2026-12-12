// Package secrets encrypts the secrets Lanvoy keeps in its record, as
// design/architecture.md describes, with one data key. During step 1 the key
// comes from a development file; step 2 seals it to the TPM.
package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"errors"
	"fmt"
)

// KeySize is the length of a data key in bytes: 256 bits, for AES-256.
const KeySize = 32

// ErrUnreadable means a secret could not be decrypted: it was changed, it
// belongs to another place, or another key encrypted it.
var ErrUnreadable = errors.New("the secret cannot be decrypted")

// Box encrypts and decrypts secrets with one data key.
type Box struct {
	aead cipher.AEAD
}

// New returns a Box that uses key, which must be KeySize bytes long.
func New(key []byte) (*Box, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("a data key has %d bytes, not %d", KeySize, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

// Seal encrypts secret. place names where the secret is kept, such as
// "authenticator of account 7"; Open refuses the result anywhere else, so a
// secret copied to another row cannot be read there.
func (b *Box) Seal(secret []byte, place string) []byte {
	return b.aead.Seal(nil, nil, secret, []byte(place)) //nolint:gosec // This AEAD chooses a random nonce itself.
}

// Open decrypts what Seal returned for the same place.
func (b *Box) Open(sealed []byte, place string) ([]byte, error) {
	secret, err := b.aead.Open(nil, nil, sealed, []byte(place))
	if err != nil {
		return nil, ErrUnreadable
	}
	return secret, nil
}

// Kept is a secret Lanvoy keeps, opened, so an export can be checked
// against it: Kind says what it is, never the secret itself.
type Kept struct {
	Kind  string
	Value []byte
}
