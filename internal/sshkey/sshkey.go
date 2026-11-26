// Package sshkey checks the SSH public keys Lanvoy puts on machines: those
// of people's profiles and of local users.
package sshkey

import (
	"crypto/rsa"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/ssh"
)

// minRSABits is the shortest RSA key Lanvoy takes.
const minRSABits = 3072

// Parse checks an SSH public key: Ed25519, ECDSA, or RSA of at least 3072
// bits. It returns the key as authorized_keys holds it, and its
// fingerprint.
func Parse(text string) (line, fingerprint string, err error) {
	key, comment, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(text)))
	if err != nil {
		return "", "", errors.New("that is not an SSH public key, such as the line in ~/.ssh/id_ed25519.pub")
	}
	switch key.Type() {
	case ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521:
	case ssh.KeyAlgoRSA:
		crypto, ok := key.(ssh.CryptoPublicKey)
		if !ok {
			return "", "", errors.New("the RSA key cannot be read")
		}
		if public, ok := crypto.CryptoPublicKey().(*rsa.PublicKey); !ok || public.N.BitLen() < minRSABits {
			return "", "", fmt.Errorf("an RSA key needs at least %d bits; an Ed25519 key is shorter and stronger", minRSABits)
		}
	default:
		return "", "", fmt.Errorf("a %s key is not taken: use Ed25519, ECDSA or RSA", key.Type())
	}
	line = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
	if comment = strings.Join(strings.Fields(comment), " "); comment != "" {
		line += " " + comment
	}
	return line, ssh.FingerprintSHA256(key), nil
}

// Fingerprint returns the fingerprint of an authorized_keys line, or the
// line itself when it holds no key.
func Fingerprint(line string) string {
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return line
	}
	return ssh.FingerprintSHA256(key)
}
