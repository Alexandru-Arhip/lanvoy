package pbs

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// fingerprintInput is what Proxmox Backup Server hashes with a key's
// identifying half to name the key: the SHA-256 of "Proxmox Backup
// Encryption Key Fingerprint".
var fingerprintInput = sha256.Sum256([]byte("Proxmox Backup Encryption Key Fingerprint"))

// Key is an encryption key for backups, in Proxmox Backup Server's key file
// format, without a passphrase, since Proxmox VE backs up unattended: JSON
// holds the file, and Fingerprint names the key as Proxmox writes it.
type Key struct {
	JSON        []byte
	Fingerprint string
	Created     time.Time
}

// keyFile is the key file's format, its fields in Proxmox's order.
type keyFile struct {
	KDF         *struct{} `json:"kdf"`
	Created     string    `json:"created"`
	Modified    string    `json:"modified"`
	Data        string    `json:"data"`
	Fingerprint string    `json:"fingerprint"`
}

// rfc3339 is how a key file writes its dates.
const rfc3339 = "2006-01-02T15:04:05-07:00"

// NewKey makes a new encryption key, created at now.
func NewKey(now time.Time) (Key, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return Key{}, err
	}
	fingerprint, err := KeyFingerprint(raw[:])
	if err != nil {
		return Key{}, err
	}
	date := now.UTC().Truncate(time.Second).Format(rfc3339)
	out, err := json.MarshalIndent(keyFile{Created: date, Modified: date, Data: base64.StdEncoding.EncodeToString(raw[:]), Fingerprint: fingerprint}, "", "  ")
	if err != nil {
		return Key{}, err
	}
	return Key{JSON: out, Fingerprint: fingerprint, Created: now.UTC().Truncate(time.Second)}, nil
}

// ReadKey reads a key file without a passphrase, and checks that the
// fingerprint it holds, if any, names its key.
func ReadKey(file []byte) (Key, error) {
	var f struct {
		KDF         json.RawMessage `json:"kdf"`
		Created     string          `json:"created"`
		Data        string          `json:"data"`
		Fingerprint string          `json:"fingerprint"`
	}
	if err := json.Unmarshal(file, &f); err != nil {
		return Key{}, fmt.Errorf("no key file: %w", err)
	}
	if len(f.KDF) > 0 && string(f.KDF) != "null" {
		return Key{}, errors.New("the key needs a passphrase")
	}
	raw, err := base64.StdEncoding.DecodeString(f.Data)
	if err != nil || len(raw) != 32 {
		return Key{}, errors.New("the key file holds no 32-byte key")
	}
	fingerprint, err := KeyFingerprint(raw)
	if err != nil {
		return Key{}, err
	}
	if f.Fingerprint != "" && !strings.EqualFold(f.Fingerprint, fingerprint) {
		return Key{}, fmt.Errorf("the key file names the key %s, and holds the key %s", f.Fingerprint, fingerprint)
	}
	created, _ := time.Parse(time.RFC3339, f.Created)
	return Key{JSON: file, Fingerprint: fingerprint, Created: created}, nil
}

// KeyFingerprint names a key as Proxmox Backup Server does: the SHA-256 of
// a fixed input followed by the key's identifying half, which PBKDF2 derives
// from the key.
func KeyFingerprint(raw []byte) (string, error) {
	id, err := pbkdf2.Key(sha256.New, string(raw), []byte("_id_key"), 10, 32)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	h.Write(fingerprintInput[:])
	h.Write(id)
	sum := h.Sum(nil)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = fmt.Sprintf("%02x", b)
	}
	return strings.Join(parts, ":"), nil
}
