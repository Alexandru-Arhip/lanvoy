// Package kube speaks the Kubernetes API, as much as
// design/features/containers.md needs: it reads a kubeconfig's contexts,
// creates Lanvoy's own account on a cluster with the credentials one gives,
// and reads the cluster's version, nodes, namespaces and workloads with
// Lanvoy's own token. It keeps nothing itself; internal/machines records
// what it reads.
//
// A cluster's API serves a certificate its own certificate authority
// signed, which the kubeconfig carries, so a client trusts that authority
// alone, and checks the name the certificate gives the address, as
// Kubernetes' own clients do.
package kube

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

const (
	// RequestTimeout bounds one request.
	RequestTimeout = 20 * time.Second

	// PageSize is how many objects one list call asks for.
	PageSize = 500

	// maxBody bounds what one answer may hold.
	maxBody = 32 << 20

	// fieldManager names Lanvoy as the owner of what it applies.
	fieldManager = "lanvoy"
)

// ErrUnauthorized means the cluster refuses the token or certificate.
var ErrUnauthorized = errors.New("the cluster refuses the credentials")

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

// Context is one of a kubeconfig's contexts.
type Context struct {
	Name    string
	Cluster string
	Current bool
}

// Access is what reaching a cluster takes: its API's address, its
// certificate authority, and a token or a client certificate with its key.
type Access struct {
	// Cluster is the name the kubeconfig gives the cluster.
	Cluster    string
	Server     string
	Authority  []byte
	Token      string
	ClientCert []byte
	ClientKey  []byte
}

// kubeconfig is the part of a kubeconfig Lanvoy reads.
type kubeconfig struct {
	CurrentContext string `yaml:"current-context"`
	Clusters       []struct {
		Name    string `yaml:"name"`
		Cluster struct {
			Server                   string `yaml:"server"`
			CertificateAuthority     string `yaml:"certificate-authority"`
			CertificateAuthorityData string `yaml:"certificate-authority-data"`
			InsecureSkipTLSVerify    bool   `yaml:"insecure-skip-tls-verify"`
			ProxyURL                 string `yaml:"proxy-url"`
		} `yaml:"cluster"`
	} `yaml:"clusters"`
	Contexts []struct {
		Name    string `yaml:"name"`
		Context struct {
			Cluster string `yaml:"cluster"`
			User    string `yaml:"user"`
		} `yaml:"context"`
	} `yaml:"contexts"`
	Users []struct {
		Name string `yaml:"name"`
		User struct {
			Token                 string    `yaml:"token"`
			TokenFile             string    `yaml:"tokenFile"`
			ClientCertificate     string    `yaml:"client-certificate"`
			ClientCertificateData string    `yaml:"client-certificate-data"`
			ClientKey             string    `yaml:"client-key"`
			ClientKeyData         string    `yaml:"client-key-data"`
			Username              string    `yaml:"username"`
			Exec                  yaml.Node `yaml:"exec"`
			AuthProvider          yaml.Node `yaml:"auth-provider"`
		} `yaml:"user"`
	} `yaml:"users"`
}

func parseKubeconfig(data []byte) (kubeconfig, error) {
	var k kubeconfig
	if err := yaml.Unmarshal(data, &k); err != nil {
		return kubeconfig{}, fmt.Errorf("read the kubeconfig: %w", err)
	}
	if len(k.Contexts) == 0 {
		return kubeconfig{}, errors.New("the kubeconfig holds no context")
	}
	return k, nil
}

// Contexts lists a kubeconfig's contexts, the current one marked.
func Contexts(data []byte) ([]Context, error) {
	k, err := parseKubeconfig(data)
	if err != nil {
		return nil, err
	}
	out := make([]Context, 0, len(k.Contexts))
	for _, c := range k.Contexts {
		out = append(out, Context{Name: c.Name, Cluster: c.Context.Cluster, Current: c.Name == k.CurrentContext})
	}
	return out, nil
}

// AccessFor returns what reaching the cluster of a kubeconfig's context
// takes: the context named, or the current one when name is empty. It
// refuses a context Lanvoy cannot use, and says why.
func AccessFor(data []byte, name string) (Access, error) {
	k, err := parseKubeconfig(data)
	if err != nil {
		return Access{}, err
	}
	if name == "" {
		name = k.CurrentContext
	}
	if name == "" {
		return Access{}, errors.New("the kubeconfig names no current context; choose one")
	}
	ci := -1
	for i, c := range k.Contexts {
		if c.Name == name {
			ci = i
		}
	}
	if ci < 0 {
		return Access{}, fmt.Errorf("the kubeconfig has no context %s", name)
	}
	ctx := k.Contexts[ci].Context
	a := Access{Cluster: ctx.Cluster}
	found := false
	for _, c := range k.Clusters {
		if c.Name != ctx.Cluster {
			continue
		}
		found = true
		switch {
		case c.Cluster.InsecureSkipTLSVerify:
			return Access{}, fmt.Errorf("the context %s skips checking the cluster's certificate; Lanvoy trusts only a certificate authority it can show, so give one with the authority's data", name)
		case c.Cluster.CertificateAuthorityData == "" && c.Cluster.CertificateAuthority != "":
			return Access{}, fmt.Errorf("the context %s names its certificate authority by a file on another computer; give a kubeconfig that holds the authority's data", name)
		case c.Cluster.CertificateAuthorityData == "":
			return Access{}, fmt.Errorf("the context %s gives no certificate authority; Lanvoy trusts only a certificate authority it can show", name)
		case c.Cluster.ProxyURL != "":
			return Access{}, fmt.Errorf("the context %s reaches the cluster through a proxy, which Lanvoy does not use", name)
		}
		authority, err := base64.StdEncoding.DecodeString(c.Cluster.CertificateAuthorityData)
		if err != nil {
			return Access{}, fmt.Errorf("the context %s: read its certificate authority: %w", name, err)
		}
		if _, err := Fingerprint(authority); err != nil {
			return Access{}, fmt.Errorf("the context %s: %w", name, err)
		}
		server, err := url.Parse(c.Cluster.Server)
		if err != nil || server.Scheme != "https" || server.Host == "" {
			return Access{}, fmt.Errorf("the context %s: the cluster's address %q is not an https URL", name, c.Cluster.Server)
		}
		a.Server, a.Authority = strings.TrimRight(c.Cluster.Server, "/"), authority
	}
	if !found {
		return Access{}, fmt.Errorf("the context %s names the cluster %s, which the kubeconfig does not hold", name, ctx.Cluster)
	}
	found = false
	for _, u := range k.Users {
		if u.Name != ctx.User {
			continue
		}
		found = true
		user := u.User
		switch {
		case !user.Exec.IsZero() || !user.AuthProvider.IsZero():
			return Access{}, fmt.Errorf("the context %s signs in through a program, which Lanvoy does not run; give a context with a token or a client certificate", name)
		case user.Token != "":
			a.Token = user.Token
		case user.ClientCertificateData != "" && user.ClientKeyData != "":
			if a.ClientCert, err = base64.StdEncoding.DecodeString(user.ClientCertificateData); err != nil {
				return Access{}, fmt.Errorf("the context %s: read its client certificate: %w", name, err)
			}
			if a.ClientKey, err = base64.StdEncoding.DecodeString(user.ClientKeyData); err != nil {
				return Access{}, fmt.Errorf("the context %s: read its client key: %w", name, err)
			}
			if _, err := tls.X509KeyPair(a.ClientCert, a.ClientKey); err != nil {
				return Access{}, fmt.Errorf("the context %s: its client certificate and key: %w", name, err)
			}
		case user.TokenFile != "" || user.ClientCertificate != "" || user.ClientKey != "":
			return Access{}, fmt.Errorf("the context %s names its credentials by files on another computer; give a kubeconfig that holds them", name)
		default:
			return Access{}, fmt.Errorf("the context %s gives neither a token nor a client certificate", name)
		}
	}
	if !found {
		return Access{}, fmt.Errorf("the context %s names the user %s, whom the kubeconfig does not hold", name, ctx.User)
	}
	return a, nil
}

// Fingerprint returns the SHA-256 fingerprint of a PEM certificate, in the
// form openssl prints it.
func Fingerprint(certificatePEM []byte) (string, error) {
	block, _ := pem.Decode(certificatePEM)
	if block == nil || block.Type != "CERTIFICATE" {
		return "", errors.New("the certificate authority is not a PEM certificate")
	}
	if _, err := x509.ParseCertificate(block.Bytes); err != nil {
		return "", fmt.Errorf("read the certificate authority: %w", err)
	}
	sum := sha256.Sum256(block.Bytes)
	pairs := make([]string, len(sum))
	for i, b := range sum {
		pairs[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(pairs, ":"), nil
}

// Client reaches one cluster's API, with one token or client certificate.
type Client struct {
	server string
	token  string
	http   *http.Client
}

// New returns a client for the cluster a reaches, trusting its certificate
// authority alone.
func New(a Access) (*Client, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(a.Authority) {
		return nil, errors.New("the cluster's certificate authority is not a PEM certificate")
	}
	config := &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	if len(a.ClientCert) > 0 {
		pair, err := tls.X509KeyPair(a.ClientCert, a.ClientKey)
		if err != nil {
			return nil, fmt.Errorf("the client certificate: %w", err)
		}
		config.Certificates = []tls.Certificate{pair}
	}
	transport := &http.Transport{TLSClientConfig: config, Proxy: nil, ForceAttemptHTTP2: true}
	return &Client{server: a.Server, token: a.Token, http: &http.Client{Transport: transport, Timeout: RequestTimeout}}, nil
}

// Close lets go of the client's connections.
func (c *Client) Close() { c.http.CloseIdleConnections() }

// do sends a request and decodes its answer into out, unless out is nil.
func (c *Client) do(ctx context.Context, method, path, contentType string, body []byte, out any) error {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.server+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return ErrUnauthorized
	}
	if resp.StatusCode >= 300 {
		var status struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &status)
		bare, _, _ := strings.Cut(path, "?")
		return &Error{Method: method, Path: bare, Status: resp.StatusCode, Message: status.Message}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("read the answer to %s %s: %w", method, path, err)
	}
	return nil
}

// Get reads one object.
func (c *Client) Get(ctx context.Context, path string, out any) error {
	return c.do(ctx, http.MethodGet, path, "", nil, out)
}

// Apply creates the object at path, or brings it in line, as Kubernetes'
// server-side apply does, owned by Lanvoy.
func (c *Client) Apply(ctx context.Context, path string, object any) error {
	body, err := json.Marshal(object)
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodPatch, path+"?fieldManager="+fieldManager+"&force=true", "application/apply-patch+yaml", body, nil)
}

// list reads every object a list path holds, a page at a time.
func (c *Client) list(ctx context.Context, path string, each func(json.RawMessage) error) error {
	next := ""
	for {
		query := url.Values{"limit": {strconv.Itoa(PageSize)}}
		if next != "" {
			query.Set("continue", next)
		}
		var page struct {
			Metadata struct {
				Continue string `json:"continue"`
			} `json:"metadata"`
			Items []json.RawMessage `json:"items"`
		}
		if err := c.Get(ctx, path+"?"+query.Encode(), &page); err != nil {
			return err
		}
		for _, item := range page.Items {
			if err := each(item); err != nil {
				return err
			}
		}
		if page.Metadata.Continue == "" {
			return nil
		}
		next = page.Metadata.Continue
	}
}

// Version returns the version of the cluster's API server, such as
// v1.34.2+k3s1.
func (c *Client) Version(ctx context.Context) (string, error) {
	var v struct {
		GitVersion string `json:"gitVersion"`
	}
	if err := c.Get(ctx, "/version", &v); err != nil {
		return "", err
	}
	return v.GitVersion, nil
}

// ID returns the cluster's identity: the UID of its kube-system namespace,
// which stays with the cluster whatever its address.
func (c *Client) ID(ctx context.Context) (string, error) {
	var ns struct {
		Metadata struct {
			UID string `json:"uid"`
		} `json:"metadata"`
	}
	if err := c.Get(ctx, "/api/v1/namespaces/kube-system", &ns); err != nil {
		return "", err
	}
	if ns.Metadata.UID == "" {
		return "", errors.New("the cluster's kube-system namespace has no UID")
	}
	return ns.Metadata.UID, nil
}
