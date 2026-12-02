// Package proxmox speaks the Proxmox VE API, as much as
// design/features/virtual-machines.md needs to read a cluster: its status,
// its resources, and each guest's configuration, snapshots and addresses. It
// keeps nothing itself; internal/machines records what it reads.
//
// Every member shows a certificate signed by its cluster's own certificate
// authority, which Lanvoy reads over SSH when it connects the cluster, so a
// client trusts that authority alone. Members' certificates name their
// addresses as each member's own setup found them, so the client checks the
// signature, not the name. Lanvoy signs in with an API token.
package proxmox

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// Port is where every member serves the API.
	Port = 8006

	// RequestTimeout bounds one request.
	RequestTimeout = 20 * time.Second

	// maxBody bounds what one answer may hold.
	maxBody = 16 << 20

	// root is where the API starts.
	root = "/api2/json"
)

// ErrUnauthorized means the cluster refuses the token.
var ErrUnauthorized = errors.New("the cluster refuses Lanvoy's API token")

// Error is a request the cluster refused, with the reason it gave.
type Error struct {
	Method, Path string
	Status       int
	Message      string
}

func (e *Error) Error() string {
	text := fmt.Sprintf("%s %s: %d", e.Method, e.Path, e.Status)
	if e.Message != "" {
		text += " " + e.Message
	}
	return text
}

// Client reaches one cluster through any of its members, with one token.
type Client struct {
	addresses []string
	token     string
	http      *http.Client
	transport *http.Transport

	poll time.Duration // How often a task is asked whether it ended.

	mu   sync.Mutex
	last int // The member that answered last, tried first.
}

// Fingerprint returns the SHA-256 fingerprint of a PEM certificate, in the
// form openssl prints it.
func Fingerprint(certificatePEM []byte) (string, error) {
	block, _ := pem.Decode(certificatePEM)
	if block == nil || block.Type != "CERTIFICATE" {
		return "", errors.New("no PEM certificate")
	}
	sum := sha256.Sum256(block.Bytes)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(parts, ":"), nil
}

// New returns a client for the cluster whose members answer at addresses,
// host names or IP addresses with an optional port, Port when none is given.
// It signs in with the token tokenID, such as lanvoy@pam!lanvoy, and its
// secret, and trusts the members' certificates only when authority, the
// cluster's own certificate authority in PEM, signed them.
func New(addresses []string, tokenID, secret string, authority []byte) (*Client, error) {
	if len(addresses) == 0 {
		return nil, errors.New("a cluster is reached through at least one member's address")
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(authority) {
		return nil, errors.New("the cluster's certificate authority is no PEM certificate")
	}
	c := &Client{token: "PVEAPIToken=" + tokenID + "=" + secret}
	for _, a := range addresses {
		if _, _, err := net.SplitHostPort(a); err != nil {
			a = net.JoinHostPort(a, strconv.Itoa(Port))
		}
		c.addresses = append(c.addresses, a)
	}
	c.transport = &http.Transport{
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			// The certificate is checked below against the cluster's own
			// authority, without its names.
			InsecureSkipVerify: true, //nolint:gosec // Verified against the cluster's authority in VerifyConnection.
			VerifyConnection: func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) == 0 {
					return errors.New("the member shows no certificate")
				}
				intermediates := x509.NewCertPool()
				for _, cert := range cs.PeerCertificates[1:] {
					intermediates.AddCert(cert)
				}
				_, err := cs.PeerCertificates[0].Verify(x509.VerifyOptions{
					Roots: roots, Intermediates: intermediates, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
				})
				if err != nil {
					return fmt.Errorf("the member's certificate is not signed by its cluster's authority: %w", err)
				}
				return nil
			},
		},
		TLSHandshakeTimeout: 10 * time.Second,
		IdleConnTimeout:     30 * time.Second,
	}
	c.http = &http.Client{Transport: c.transport}
	return c, nil
}

// Close lets go of the client's open connections.
func (c *Client) Close() {
	c.transport.CloseIdleConnections()
}

// get reads path into out, from the member that answered last, or else the
// next one that answers. A refusal comes from a member that answered, so it
// is not tried elsewhere.
func (c *Client) get(ctx context.Context, path string, out any) error {
	c.mu.Lock()
	first := c.last
	c.mu.Unlock()
	var errs []error
	for i := range c.addresses {
		n := (first + i) % len(c.addresses)
		err := c.getFrom(ctx, c.addresses[n], path, out)
		var refused *Error
		if err == nil || errors.As(err, &refused) || errors.Is(err, ErrUnauthorized) {
			c.mu.Lock()
			c.last = n
			c.mu.Unlock()
			return err
		}
		if ctx.Err() != nil {
			return err
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (c *Client) getFrom(ctx context.Context, address, path string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+address+root+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("reach %s: %w", address, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return fmt.Errorf("read the answer of %s: %w", address, err)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return ErrUnauthorized
	}
	if resp.StatusCode != http.StatusOK {
		return &Error{Method: http.MethodGet, Path: path, Status: resp.StatusCode, Message: reason(resp, body)}
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return fmt.Errorf("read %s from %s: %w", path, address, err)
	}
	if err := json.Unmarshal(envelope.Data, out); err != nil {
		return fmt.Errorf("read %s from %s: %w", path, address, err)
	}
	return nil
}

// reason is what a refusal says: the message in its body, or else the one
// Proxmox VE puts in the status line.
func reason(resp *http.Response, body []byte) string {
	var e struct {
		Message string            `json:"message"`
		Errors  map[string]string `json:"errors"`
	}
	if json.Unmarshal(body, &e) == nil {
		text := strings.TrimSpace(e.Message)
		for field, why := range e.Errors {
			text = strings.TrimSpace(text + " " + field + ": " + strings.TrimSpace(why))
		}
		if text != "" {
			return text
		}
	}
	_, text, _ := strings.Cut(resp.Status, " ")
	return strings.TrimSpace(text)
}

// Version is the Proxmox VE version a member runs.
type Version struct {
	Version string `json:"version"`
	Release string `json:"release"`
}

// Version reads the version of the member that answers, which also proves
// the token works.
func (c *Client) Version(ctx context.Context) (Version, error) {
	var v Version
	err := c.get(ctx, "/version", &v)
	return v, err
}

// guestPath is where a guest's own paths start.
func guestPath(node, kind string, id int) string {
	return "/nodes/" + url.PathEscape(node) + "/" + kind + "/" + strconv.Itoa(id)
}
