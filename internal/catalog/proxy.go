package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
)

// ProxyKind sets the company's HTTPS proxy, through which Lanvoy downloads
// the catalog's images. Undoing it sets the one before.
const ProxyKind = "set-catalog-proxy"

// ProxyParameters name the proxy to set, empty for none, and the one set
// when the change was asked for, which undoing it sets again.
type ProxyParameters struct {
	Proxy    string `json:"proxy"`
	Previous string `json:"previous"`
}

// checkProxy fails unless proxy is empty or an HTTP or HTTPS URL of a host,
// with no more than a port.
func checkProxy(proxy string) error {
	if proxy == "" {
		return nil
	}
	u, err := url.Parse(proxy)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
		return fmt.Errorf("%q is not a proxy's address, such as http://proxy.example.com:3128", proxy)
	}
	if u.User != nil {
		return errors.New("Lanvoy keeps no proxy credentials in the address; use a proxy that lets the Lanvoy machine through") //nolint:staticcheck // Lanvoy is a name.
	}
	return nil
}

// ProxyParametersFor names proxy, in place of the one set now.
func (s *Store) ProxyParametersFor(ctx context.Context, proxy string) (ProxyParameters, error) {
	proxy = strings.TrimSuffix(strings.TrimSpace(proxy), "/")
	if err := checkProxy(proxy); err != nil {
		return ProxyParameters{}, err
	}
	current, err := s.Proxy(ctx)
	if err != nil {
		return ProxyParameters{}, err
	}
	if current == proxy {
		return ProxyParameters{}, errors.New("that proxy is set already")
	}
	return ProxyParameters{Proxy: proxy, Previous: current}, nil
}

// Kinds returns the actions this package adds to the change engine.
func (s *Store) Kinds() map[string]changes.Kind {
	return map[string]changes.Kind{ProxyKind: s.proxyAction}
}

func (s *Store) proxyAction(raw json.RawMessage) (changes.Action, error) {
	var p ProxyParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if err := checkProxy(p.Proxy); err != nil {
		return nil, err
	}
	return &setProxy{s: s, p: p}, nil
}

type setProxy struct {
	s *Store
	p ProxyParameters
}

func (a *setProxy) Targets() []string { return []string{"Lanvoy's catalog proxy"} }

// Access: the proxy changes no access.
func (a *setProxy) Access() bool { return false }

func (a *setProxy) Steps(context.Context) ([]changes.Step, error) {
	return []changes.Step{&proxyStep{a: a}}, nil
}

// Undo sets the proxy before again.
func (a *setProxy) Undo() (string, any) {
	return ProxyKind, ProxyParameters{Proxy: a.p.Previous, Previous: a.p.Proxy}
}

type proxyStep struct{ a *setProxy }

func proxyText(proxy string) string {
	if proxy == "" {
		return "directly"
	}
	return "through " + proxy
}

func (st *proxyStep) Name() string {
	return fmt.Sprintf("Download the catalog's images %s, in place of %s", proxyText(st.a.p.Proxy), proxyText(st.a.p.Previous))
}

func (st *proxyStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

func (st *proxyStep) Done(ctx context.Context) (bool, error) {
	proxy, err := st.a.s.Proxy(ctx)
	return err == nil && proxy == st.a.p.Proxy, err
}

func (st *proxyStep) Do(ctx context.Context) error {
	_, err := st.a.s.db.Exec(ctx, "UPDATE facts.catalog_proxy SET url = $1", st.a.p.Proxy)
	return err
}

func (st *proxyStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = errors.New("the proxy set differs from the one given")
	}
	return err
}
