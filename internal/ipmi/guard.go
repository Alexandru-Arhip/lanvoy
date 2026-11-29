package ipmi

import (
	"context"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // IPMI's cipher suite 3 signs with HMAC-SHA1, which stays sound as a MAC.
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"net"
	"sync"
)

// ErrTampered is a reply inside a session that the session's integrity key
// did not sign, or that came unsigned or unencrypted: someone on the way
// changed it, or wrote it.
var ErrTampered = errors.New("a reply from the IPMI interface failed its integrity check")

// The RMCP+ payload types the guard reads, from the IPMI 2.0 specification,
// table 13-16.
const (
	payloadIPMI         = 0x00
	payloadSOL          = 0x01
	payloadOpenRequest  = 0x10
	payloadOpenResponse = 0x11
	payloadRAKP1        = 0x12
	payloadRAKP2        = 0x13
	payloadRAKP4        = 0x15

	formatRMCPPlus = 0x06
	classIPMI      = 0x07

	// The algorithms of cipher suites 3 and 17, the only ones Lanvoy
	// offers.
	authSHA1        = 0x01
	authSHA256      = 0x03
	integritySHA196 = 0x01
	integritySHA256 = 0x04
	cryptAES128     = 0x01
)

// guard checks every reply the IPMI interface sends inside a session, which
// go-ipmi decodes without checking: it must come signed and encrypted, carry
// the integrity code the session's key gives it, and be newer than the last.
// It learns the session's key from the session setup it sees pass, and the
// password Lanvoy signs in with.
type guard struct {
	password string

	mu        sync.Mutex
	consoleID uint32
	authAlg   byte
	integrity byte
	crypt     byte
	rm        []byte
	role      byte
	username  []byte
	k1        []byte
	active    bool
	lastSeq   uint32
}

// dialer hands go-ipmi connections that the guard watches.
type dialer struct{ g *guard }

func (d dialer) Dial(network, address string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, address)
}

func (d dialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return &guardedConn{Conn: conn, g: d.g}, nil
}

type guardedConn struct {
	net.Conn
	g *guard
}

func (c *guardedConn) Write(p []byte) (int, error) {
	c.g.sent(p)
	return c.Conn.Write(p)
}

// Read returns the next reply that passes the guard. A stale one, older than
// the last reply taken, is dropped: a resent reply, or one replayed.
func (c *guardedConn) Read(p []byte) (int, error) {
	for {
		n, err := c.Conn.Read(p)
		if err != nil {
			return n, err
		}
		fresh, err := c.g.received(p[:n])
		if err != nil {
			return 0, err
		}
		if fresh {
			return n, nil
		}
	}
}

// packet is an RMCP+ packet's session header and payload.
type packet struct {
	kind              byte
	encrypted, signed bool
	session, sequence uint32
	payload           []byte
	// raw is the whole packet, without the RMCP header.
	raw []byte
}

// parse reads an RMCP+ packet; ok is false for anything else, such as an
// RMCP ping, or a packet in IPMI 1.5's format.
func parse(b []byte) (packet, bool) {
	if len(b) < 16 || b[3]&0x1f != classIPMI || b[4] != formatRMCPPlus {
		return packet{}, false
	}
	p := packet{raw: b[4:]}
	p.kind = b[5] & 0x3f
	p.encrypted, p.signed = b[5]&0x80 != 0, b[5]&0x40 != 0
	p.session = binary.LittleEndian.Uint32(b[6:10])
	p.sequence = binary.LittleEndian.Uint32(b[10:14])
	length := int(binary.LittleEndian.Uint16(b[14:16]))
	if len(b) < 16+length {
		return p, false
	}
	p.payload = b[16 : 16+length]
	return p, true
}

// sent learns the session's parameters from the requests Lanvoy sends.
func (g *guard) sent(b []byte) {
	p, ok := parse(b)
	if !ok {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	switch p.kind {
	case payloadOpenRequest:
		if len(p.payload) >= 8 {
			// A new session: forget the last one's.
			g.consoleID = binary.LittleEndian.Uint32(p.payload[4:8])
			g.authAlg, g.integrity, g.crypt, g.role = 0, 0, 0, 0
			g.rm, g.username, g.k1 = nil, nil, nil
			g.active, g.lastSeq = false, 0
		}
	case payloadRAKP1:
		if len(p.payload) >= 28 && len(p.payload) >= 28+int(p.payload[27]) {
			g.rm = append([]byte(nil), p.payload[8:24]...)
			g.role = p.payload[24]
			g.username = append([]byte(nil), p.payload[28:28+int(p.payload[27])]...)
		}
	}
}

// received checks a reply; fresh is false for a stale one. Once the session
// is set up, every reply must pass check: go-ipmi would take a packet in IPMI
// 1.5's format, an RMCP ping or a session setup message for the answer it
// waits for.
func (g *guard) received(b []byte) (fresh bool, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p, ok := parse(b)
	if g.active {
		if !ok {
			return false, fmt.Errorf("%w: it came outside the session's protection", ErrTampered)
		}
		return g.check(p)
	}
	if !ok {
		return true, nil
	}
	switch p.kind {
	case payloadOpenResponse:
		if len(p.payload) >= 33 && p.payload[1] == 0 {
			g.authAlg, g.integrity, g.crypt = p.payload[16]&0x3f, p.payload[24]&0x3f, p.payload[32]&0x3f
		}
	case payloadRAKP2:
		if len(p.payload) >= 24 && p.payload[1] == 0 && g.rm != nil {
			g.k1, err = g.sessionKey(p.payload[8:24])
		}
	case payloadRAKP4:
		// go-ipmi checks its integrity code, which the session key gives.
		g.active = g.k1 != nil
	default:
		if p.session != 0 {
			return false, fmt.Errorf("%w: it came in a session that never began", ErrTampered)
		}
	}
	return true, err
}

// check verifies a reply inside the session.
func (g *guard) check(p packet) (bool, error) {
	if p.kind != payloadIPMI && p.kind != payloadSOL {
		return false, fmt.Errorf("%w: it carries payload type %#x", ErrTampered, p.kind)
	}
	if !p.signed || !p.encrypted {
		return false, fmt.Errorf("%w: it came unsigned or unencrypted", ErrTampered)
	}
	if p.session != g.consoleID {
		return false, fmt.Errorf("%w: it belongs to another session", ErrTampered)
	}
	size := 12
	if g.integrity == integritySHA256 {
		size = 16
	}
	signedEnd := len(p.raw) - size
	if signedEnd < 12+len(p.payload)+2 || p.raw[signedEnd-1] != 0x07 {
		return false, fmt.Errorf("%w: its trailer is malformed", ErrTampered)
	}
	mac := hmac.New(g.integrityHash(), g.k1)
	mac.Write(p.raw[:signedEnd])
	if !hmac.Equal(mac.Sum(nil)[:size], p.raw[signedEnd:]) {
		return false, ErrTampered
	}
	if p.sequence <= g.lastSeq {
		return false, nil
	}
	g.lastSeq = p.sequence
	return true, nil
}

// sessionKey derives K1, the key that signs the session's packets, from the
// session setup, as the IPMI 2.0 specification's sections 13.31 and 13.32
// say. Lanvoy signs in without a key of the interface's own, Kg, so the
// password, padded to 20 bytes, takes its place; an interface that sets one
// fails the sign-in.
func (g *guard) sessionKey(rc []byte) ([]byte, error) {
	if g.integrity != integritySHA196 && g.integrity != integritySHA256 || g.crypt != cryptAES128 {
		return nil, fmt.Errorf("%w: the session it opened neither signs nor encrypts as Lanvoy asked", ErrTampered)
	}
	var auth func() hash.Hash
	switch g.authAlg {
	case authSHA1:
		auth = sha1.New
	case authSHA256:
		auth = sha256.New
	default:
		return nil, fmt.Errorf("%w: the session it opened authenticates with algorithm %#x", ErrTampered, g.authAlg)
	}
	kuid := make([]byte, 20)
	copy(kuid, g.password)
	mac := hmac.New(auth, kuid)
	mac.Write(g.rm)
	mac.Write(rc)
	mac.Write([]byte{g.role, byte(len(g.username))}) //nolint:gosec // RAKP 1 gave the name with its length in one byte.
	mac.Write(g.username)
	sik := mac.Sum(nil)
	mac = hmac.New(auth, sik)
	for range 20 {
		mac.Write([]byte{0x01})
	}
	return mac.Sum(nil), nil
}

func (g *guard) integrityHash() func() hash.Hash {
	if g.integrity == integritySHA256 {
		return sha256.New
	}
	return sha1.New
}
