//go:build !tinygo

package safehttp

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

// lookupIPAddr resolves the destination of a request sent through a forward
// proxy. It is a variable so tests can resolve names without DNS.
var lookupIPAddr = net.DefaultResolver.LookupIPAddr

func newClient(base *http.Client, opts Options) *http.Client {
	c := http.Client{Timeout: defaultTimeout}
	if base != nil {
		c = *base
	}

	transport, _ := http.DefaultTransport.(*http.Transport)
	transport = transport.Clone()
	if base != nil {
		if t, ok := base.Transport.(*http.Transport); ok && t != nil {
			transport = t.Clone()
		}
	}

	underlying := transport.DialContext
	if underlying == nil {
		d := &net.Dialer{Timeout: dialTimeout}
		underlying = d.DialContext
	}

	gate := newGate(opts)
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		return gate.dial(ctx, network, addr, underlying)
	}
	transport.Proxy = guardProxy(transport.Proxy, gate)
	c.Transport = transport

	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= MaxRedirects {
			return fmt.Errorf("safehttp: stopped after %d redirects", MaxRedirects)
		}
		return validateRedirect(req.URL)
	}
	return &c
}

// guardProxy wraps proxy so that a request sent through a forward proxy is
// held to the same address rules as a direct one. The dial gate only sees the
// address it connects to, which for a proxied request is the forward proxy.
//
// The destination is resolved here and every address must pass. A host that
// cannot be resolved locally is passed on, since networks that route all
// traffic through a forward proxy often resolve public names only there.
func guardProxy(proxy func(*http.Request) (*url.URL, error), gate *ipGate) func(*http.Request) (*url.URL, error) {
	if proxy == nil {
		return nil
	}
	return func(req *http.Request) (*url.URL, error) {
		proxyURL, err := proxy(req)
		if err != nil || proxyURL == nil {
			return proxyURL, err
		}
		if err := gate.checkProxied(req.Context(), req.URL.Hostname()); err != nil {
			return nil, err
		}
		return proxyURL, nil
	}
}

func (g *ipGate) checkProxied(ctx context.Context, host string) error {
	host, err := asciiHost(host)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); ip != nil {
		return g.checkHost(host, ip)
	}
	if err := CheckNumericHost(host); err != nil {
		return err
	}
	addrs, err := lookupIPAddr(ctx, host)
	if err != nil {
		return nil //nolint:nilerr // the forward proxy resolves names this host cannot
	}
	for _, addr := range addrs {
		if err := g.checkHost(host, addr.IP); err != nil {
			return err
		}
	}
	return nil
}

// asciiHost maps host with the IDNA profile net/http uses for the request
// it sends to the forward proxy, so the checks see the host the forward
// proxy receives. ASCII hosts are left alone, as net/http does.
func asciiHost(host string) (string, error) {
	for i := 0; i < len(host); i++ {
		if host[i] >= utf8.RuneSelf {
			mapped, err := idna.Lookup.ToASCII(host)
			if err != nil {
				return "", fmt.Errorf("safehttp: refusing to connect to %q: %w", host, err)
			}
			return mapped, nil
		}
	}
	return host, nil
}
