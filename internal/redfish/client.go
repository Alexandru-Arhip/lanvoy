// Package redfish speaks Redfish to a management interface, as much as
// design/features/bare-metal.md needs: the one system it manages, Lanvoy's
// own account, the power state and health, the hardware, the firmware
// versions, the identity, and the power actions. It keeps nothing itself;
// internal/machines records what it reads.
//
// Management interfaces mostly show certificates they signed themselves, so
// a client trusts one certificate, by its SHA-256 fingerprint, as Lanvoy
// trusts a machine's SSH host key. Every request signs in on its own, with
// HTTP basic authentication over that connection, which every vendor
// accepts.
package redfish

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// RequestTimeout bounds one request: management interfaces are slow,
	// and some take seconds to answer.
	RequestTimeout = 30 * time.Second

	// maxBody bounds what one answer may hold.
	maxBody = 4 << 20

	// root is where every Redfish service starts.
	root = "/redfish/v1/"
)

var (
	// ErrCertificateChanged means the interface shows another certificate
	// than the one the client trusts.
	ErrCertificateChanged = errors.New("the management interface shows another certificate than the one Lanvoy trusts")

	// ErrUnauthorized means the interface refuses the account.
	ErrUnauthorized = errors.New("the management interface refuses the account")
)

// Error is a request the interface refused, with the reason it gave.
type Error struct {
	Method, Path string
	Status       int
	Message      string
}

func (e *Error) Error() string {
	text := fmt.Sprintf("%s %s: %d %s", e.Method, e.Path, e.Status, http.StatusText(e.Status))
	if e.Message != "" {
		text += ": " + e.Message
	}
	return text
}

// missing reports whether a request found nothing at its path.
func missing(err error) bool {
	var e *Error
	return errors.As(err, &e) && (e.Status == http.StatusNotFound || e.Status == http.StatusNotImplemented)
}

// Client reaches one management interface with one account.
type Client struct {
	base               string
	username, password string
	http               *http.Client
	transport          *http.Transport

	mu   sync.Mutex
	seen string // The fingerprint of the certificate the interface showed last.
}

// CheckAddress checks a management interface's address: a host name or an
// IP address, with a port when it is not 443.
func CheckAddress(address string) error {
	host := address
	if h, port, err := net.SplitHostPort(address); err == nil {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("%q has no usable port", address)
		}
		host = h
	}
	if host == "" || strings.ContainsAny(host, "/?#@ \t") || strings.Contains(address, "://") {
		return fmt.Errorf("%q is not a host name or an IP address, with an optional port", address)
	}
	return nil
}

// New returns a client for the interface at address, signing in as username
// with password. A non-empty pin is the fingerprint of the one certificate
// the interface may show; with none, it may show any, and Certificate tells
// which it showed.
func New(address, username, password, pin string) *Client {
	c := &Client{base: "https://" + address, username: username, password: password}
	c.transport = &http.Transport{
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			// The certificate is checked below against the pinned
			// fingerprint, not against certificate authorities, which
			// management interfaces' own certificates do not chain to.
			InsecureSkipVerify: true, //nolint:gosec // Checked against the pinned fingerprint in VerifyConnection.
			VerifyConnection: func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) == 0 {
					return errors.New("the management interface shows no certificate")
				}
				seen := Fingerprint(cs.PeerCertificates[0].Raw)
				c.mu.Lock()
				c.seen = seen
				c.mu.Unlock()
				if pin != "" && seen != pin {
					return ErrCertificateChanged
				}
				return nil
			},
		},
		TLSHandshakeTimeout: 15 * time.Second,
		IdleConnTimeout:     30 * time.Second,
	}
	// Each request is bounded by its own context.
	c.http = &http.Client{Transport: c.transport}
	return c
}

// Close lets go of the client's open connections.
func (c *Client) Close() {
	c.transport.CloseIdleConnections()
}

// Certificate returns the fingerprint of the certificate the interface
// showed last.
func (c *Client) Certificate() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.seen
}

// Fingerprint returns a certificate's SHA-256 fingerprint, as management
// interfaces show it: pairs of hexadecimal digits, separated by colons.
func Fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(parts, ":")
}

// get reads the resource at path into v.
func (c *Client) get(ctx context.Context, path string, v any) error {
	body, _, err := c.do(ctx, http.MethodGet, path, nil, true, RequestTimeout)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	return nil
}

// send sends a request with a JSON body and returns where the interface says
// the result is, if it says.
func (c *Client) send(ctx context.Context, method, path string, body any) (string, error) {
	_, location, err := c.do(ctx, method, path, body, true, RequestTimeout)
	return location, err
}

// do sends one request, within timeout. Only paths on the interface are
// followed: a link the interface gives is a path, never another host.
func (c *Client) do(ctx context.Context, method, path string, body any, signIn bool, timeout time.Duration) ([]byte, string, error) {
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return nil, "", fmt.Errorf("the management interface links to %q, which is no path on it", path)
	}
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, "", err
		}
		reader = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("OData-Version", "4.0")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if signIn {
		req.SetBasicAuth(c.username, c.password)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if errors.Is(err, ErrCertificateChanged) {
			return nil, "", ErrCertificateChanged
		}
		return nil, "", fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, "", fmt.Errorf("%s %s: %w", method, path, err)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, "", ErrUnauthorized
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, "", &Error{Method: method, Path: path, Status: resp.StatusCode, Message: reason(data)}
	}
	return data, resp.Header.Get("Location"), nil
}

// reason returns the messages of a Redfish error, which say what the
// interface refused, such as a password its rules do not allow.
func reason(body []byte) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
			Info    []struct {
				Message string `json:"Message"`
			} `json:"@Message.ExtendedInfo"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &e) != nil {
		return ""
	}
	var messages []string
	for _, i := range e.Error.Info {
		if i.Message != "" {
			messages = append(messages, i.Message)
		}
	}
	if len(messages) == 0 && e.Error.Message != "" {
		messages = append(messages, e.Error.Message)
	}
	return strings.Join(messages, " ")
}
