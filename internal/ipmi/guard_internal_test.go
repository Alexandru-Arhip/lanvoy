package ipmi

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"strings"
	"testing"

	"github.com/bougou/go-ipmi/pkg/crypto"
	"github.com/bougou/go-ipmi/pkg/types"
)

const consoleID = 0x11223344

// rmcpPlus builds an RMCP+ packet of a payload type, with the encrypted and
// signed flags in flags.
func rmcpPlus(kind, flags byte, session, sequence uint32, payload []byte) []byte {
	b := []byte{0x06, 0x00, 0xff, classIPMI, formatRMCPPlus, kind | flags}
	b = binary.LittleEndian.AppendUint32(b, session)
	b = binary.LittleEndian.AppendUint32(b, sequence)
	b = binary.LittleEndian.AppendUint16(b, uint16(len(payload))) //nolint:gosec // A test packet is short.
	return append(b, payload...)
}

// sign adds the trailer HMAC-SHA256-128 gives a packet under key.
func sign(key, b []byte) []byte {
	pad := (4 - (len(b)-4+2)%4) % 4
	for range pad {
		b = append(b, 0xff)
	}
	b = append(b, byte(pad), 0x07)
	mac := hmac.New(sha256.New, key)
	mac.Write(b[4:])
	return append(b, mac.Sum(nil)[:16]...)
}

// reply is a signed, encrypted reply inside the session.
func reply(key []byte, sequence uint32) []byte {
	return sign(key, rmcpPlus(payloadIPMI, 0xc0, consoleID, sequence, make([]byte, 32)))
}

// session sets a guard up as a session over cipher suite 17 sets it up, and
// returns the key that signs the session's packets, as go-ipmi derives it.
func session(t *testing.T, password string) (*guard, []byte) {
	t.Helper()
	g := &guard{password: password}
	open := make([]byte, 32)
	binary.LittleEndian.PutUint32(open[4:8], consoleID)
	g.sent(rmcpPlus(payloadOpenRequest, 0, 0, 0, open))
	answer := make([]byte, 36)
	answer[16], answer[24], answer[32] = authSHA256, integritySHA256, cryptAES128
	if _, err := g.received(rmcpPlus(payloadOpenResponse, 0, 0, 0, answer)); err != nil {
		t.Fatal(err)
	}
	rm, rc := []byte("console-random-1"), []byte("bmc-random-bytes")
	rakp1 := append(make([]byte, 28), "lanvoy"...)
	copy(rakp1[8:24], rm)
	rakp1[24], rakp1[27] = 0x14, byte(len("lanvoy"))
	g.sent(rmcpPlus(payloadRAKP1, 0, 0, 0, rakp1))
	rakp2 := make([]byte, 72)
	copy(rakp2[8:24], rc)
	if _, err := g.received(rmcpPlus(payloadRAKP2, 0, 0, 0, rakp2)); err != nil {
		t.Fatal(err)
	}
	if _, err := g.received(rmcpPlus(payloadRAKP4, 0, 0, 0, make([]byte, 24))); err != nil {
		t.Fatal(err)
	}
	_, k1, _, err := crypto.DeriveSessionKeys(types.AuthAlg_HMAC_SHA256, rm, rc, 0x14, "lanvoy", crypto.PadPassword20([]byte(password)))
	if err != nil {
		t.Fatal(err)
	}
	return g, k1
}

func TestTheGuardTakesSignedRepliesOnceAndInOrder(t *testing.T) {
	g, key := session(t, "Ab3-cdefghijklmn")
	for _, c := range []struct {
		sequence uint32
		fresh    bool
	}{{5, true}, {5, false}, {4, false}, {6, true}} {
		fresh, err := g.received(reply(key, c.sequence))
		if err != nil || fresh != c.fresh {
			t.Errorf("sequence %d: fresh %v, %v; want fresh %v", c.sequence, fresh, err, c.fresh)
		}
	}
}

func TestTheGuardRefusesWhatTheSessionKeyDidNotSign(t *testing.T) {
	for _, c := range []struct {
		name   string
		packet func(key []byte) []byte
		reason string
	}{
		{"signed with another key", func([]byte) []byte { return reply([]byte("another key"), 7) }, ""},
		{"changed on the way", func(key []byte) []byte { b := reply(key, 7); b[20] ^= 1; return b }, ""},
		{"unsigned", func([]byte) []byte { return rmcpPlus(payloadIPMI, 0x80, consoleID, 7, make([]byte, 32)) }, "unsigned or unencrypted"},
		{"unencrypted", func(key []byte) []byte { return sign(key, rmcpPlus(payloadIPMI, 0x40, consoleID, 7, make([]byte, 32))) }, "unsigned or unencrypted"},
		{"in IPMI 1.5's format", func(key []byte) []byte { b := reply(key, 7); b[4] = 0x00; return b }, "outside the session's protection"},
		{"another session's", func(key []byte) []byte { return sign(key, rmcpPlus(payloadIPMI, 0xc0, 99, 7, make([]byte, 32))) }, "belongs to another session"},
		{"a session setup message", func(key []byte) []byte {
			return sign(key, rmcpPlus(payloadRAKP4, 0xc0, consoleID, 7, make([]byte, 24)))
		}, "carries payload type"},
	} {
		t.Run(c.name, func(t *testing.T) {
			g, key := session(t, "Ab3-cdefghijklmn")
			_, err := g.received(c.packet(key))
			if !errors.Is(err, ErrTampered) || !strings.Contains(err.Error(), c.reason) {
				t.Errorf("got %v, want %v for %q", err, ErrTampered, c.reason)
			}
		})
	}
}

func TestTheGuardRefusesASessionThatDoesNotEncrypt(t *testing.T) {
	g := &guard{password: "secret"}
	g.sent(rmcpPlus(payloadOpenRequest, 0, 0, 0, make([]byte, 32)))
	answer := make([]byte, 36)
	answer[16], answer[24], answer[32] = authSHA1, integritySHA196, 0
	_, _ = g.received(rmcpPlus(payloadOpenResponse, 0, 0, 0, answer))
	rakp1 := append(make([]byte, 28), "lanvoy"...)
	rakp1[27] = 6
	g.sent(rmcpPlus(payloadRAKP1, 0, 0, 0, rakp1))
	if _, err := g.received(rmcpPlus(payloadRAKP2, 0, 0, 0, make([]byte, 40))); !errors.Is(err, ErrTampered) {
		t.Errorf("got %v", err)
	}
	if _, err := (&guard{}).received(reply([]byte("k"), 1)); !errors.Is(err, ErrTampered) {
		t.Errorf("a reply in a session that never began: %v", err)
	}
}
