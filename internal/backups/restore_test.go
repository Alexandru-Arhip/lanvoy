package backups

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/Alexandru-Arhip/lanvoy/internal/certificate"
)

func TestABackupIsListedDownloadedAndOpenedWithTheRecoveryKey(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	st := newStorage(t)
	f.set(t, st.destination())
	first, err := f.s.BackUp(t.Context(), 0)
	if err != nil {
		t.Fatalf("back up: %v", err)
	}
	f.s.now = func() time.Time { return time.Now().Add(time.Hour) }
	second, err := f.s.BackUp(t.Context(), 0)
	if err != nil {
		t.Fatalf("back up: %v", err)
	}

	list, err := List(t.Context(), st.destination())
	if err != nil || len(list) != 2 || list[0].Name != second.Object || list[1].Name != first.Object {
		t.Fatalf("the backups listed are %+v, %v; want the two, newest first", list, err)
	}
	var stored bytes.Buffer
	if err := Download(t.Context(), st.destination(), second.Object, &stored); err != nil {
		t.Fatalf("download: %v", err)
	}

	other, _ := age.GenerateX25519Identity()
	if _, err := Open(bytes.NewReader(stored.Bytes()), other); err == nil || !strings.Contains(err.Error(), "does not open") {
		t.Errorf("another key: %v, want a refusal", err)
	}
	a, err := Open(bytes.NewReader(stored.Bytes()), f.recovery)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	record, err := io.ReadAll(a.Record)
	if err != nil || !bytes.Equal(record, f.dump) || a.Meta.Format != 1 || string(a.Settings) != "LANVOY_LISTEN=:443\n" {
		t.Errorf("the archive holds meta %+v, settings %q and %d bytes of record, %v", a.Meta, a.Settings, len(record), err)
	}

	// A damaged backup fails as it is read.
	damaged := bytes.Clone(stored.Bytes())
	damaged[len(damaged)/2] ^= 1
	if a, err := Open(bytes.NewReader(damaged), f.recovery); err == nil {
		if _, err := io.ReadAll(a.Record); err == nil {
			t.Error("a damaged backup was read without an error")
		}
	}
}

func TestAStorageCertificateIsTrustedByItsFingerprint(t *testing.T) {
	t.Parallel()
	st := newStorage(t)
	d := st.destination()
	d.Authority = ""
	if _, err := List(t.Context(), d); !UnknownAuthority(err) {
		t.Fatalf("storage no trusted authority signed: %v, want an unknown authority", err)
	}
	fingerprint, err := PeerFingerprint(t.Context(), d.Endpoint)
	if err != nil || fingerprint != certificate.Fingerprint(st.server.Certificate().Raw) {
		t.Fatalf("the fingerprint read is %s, %v; want the storage's", fingerprint, err)
	}
	d.Fingerprint = fingerprint
	if _, err := List(t.Context(), d); err != nil {
		t.Errorf("the certificate trusted by its fingerprint: %v", err)
	}
	d.Fingerprint = strings.Repeat("00:", 31) + "00"
	if _, err := List(t.Context(), d); err == nil {
		t.Error("another certificate's fingerprint was accepted")
	}
}
