//go:build !tinygo

package fetch

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"time"
	"unicode/utf8"

	"github.com/git-pkgs/registries/safehttp"
	"github.com/rs/dnscache"
	"golang.org/x/net/idna"
)

const (
	dnsRefreshInterval    = 5 * time.Minute
	dialTimeout           = 30 * time.Second
	dialKeepAlive         = 30 * time.Second
	responseHeaderTimeout = 60 * time.Second
	maxIdleConns          = 100
	maxIdleConnsPerHost   = 10
	idleConnTimeout       = 90 * time.Second
	tlsHandshakeTimeout   = 10 * time.Second
)

// proxyFromEnvironment picks the forward proxy for a request. It is a
// variable so tests can route requests through a test proxy, since
// http.ProxyFromEnvironment reads the environment only once per process.
var proxyFromEnvironment = http.ProxyFromEnvironment

func (f *Fetcher) initHTTPClient() {
	resolver := &dnscache.Resolver{}
	stop := make(chan struct{})
	f.stop = stop
	go func() {
		ticker := time.NewTicker(dnsRefreshInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				resolver.Refresh(true)
			case <-stop:
				return
			}
		}
	}()

	// f.ipChecker is set after the options are applied, so read it per call.
	check := func(host string, ip net.IP) error { return f.ipChecker.Check(host, ip) }

	dialer := &net.Dialer{
		Timeout:   dialTimeout,
		KeepAlive: dialKeepAlive,
	}
	f.client = &http.Client{
		Timeout: httpClientTimeout,
		Transport: &http.Transport{
			Proxy: guardProxy(proxyFromEnvironment, check, resolver.LookupHost),
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				host, port, err := net.SplitHostPort(addr)
				if err != nil {
					return nil, err
				}
				ips, err := resolver.LookupHost(ctx, host)
				if err != nil {
					return nil, err
				}
				// Dial the checked IP directly to prevent DNS rebinding.
				var lastErr error
				for _, ip := range ips {
					if parsed := net.ParseIP(ip); parsed != nil {
						if err := check(host, parsed); err != nil {
							lastErr = err
							continue
						}
					}
					conn, derr := dialer.DialContext(ctx, network, net.JoinHostPort(ip, port))
					if derr == nil {
						return conn, nil
					}
					lastErr = derr
				}
				if lastErr == nil {
					return nil, fmt.Errorf("no IPs resolved for %s", host)
				}
				return nil, fmt.Errorf("dialing %s: %w", host, lastErr)
			},
			MaxIdleConns:          maxIdleConns,
			MaxIdleConnsPerHost:   maxIdleConnsPerHost,
			IdleConnTimeout:       idleConnTimeout,
			TLSHandshakeTimeout:   tlsHandshakeTimeout,
			ResponseHeaderTimeout: responseHeaderTimeout,
			ExpectContinueTimeout: 1 * time.Second,
		},
	}
}

// guardProxy checks the destination of a proxied request, since DialContext
// only sees the forward proxy's address. A host that cannot be resolved
// locally is passed on: some networks resolve public names only at the proxy.
func guardProxy(
	proxy func(*http.Request) (*url.URL, error),
	check func(host string, ip net.IP) error,
	lookup func(ctx context.Context, host string) ([]string, error),
) func(*http.Request) (*url.URL, error) {
	if proxy == nil {
		return nil
	}
	return func(req *http.Request) (*url.URL, error) {
		proxyURL, err := proxy(req)
		if err != nil || proxyURL == nil {
			return proxyURL, err
		}
		if err := checkProxiedHost(req.Context(), req.URL.Hostname(), check, lookup); err != nil {
			return nil, err
		}
		return proxyURL, nil
	}
}

func checkProxiedHost(
	ctx context.Context,
	host string,
	check func(host string, ip net.IP) error,
	lookup func(ctx context.Context, host string) ([]string, error),
) error {
	host, err := asciiHost(host)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); ip != nil {
		return check(host, ip)
	}
	if err := safehttp.CheckNumericHost(host); err != nil {
		return err
	}
	addrs, err := lookup(ctx, host)
	if err != nil {
		return nil //nolint:nilerr // the forward proxy resolves names this host cannot
	}
	for _, addr := range addrs {
		if ip := net.ParseIP(addr); ip != nil {
			if err := check(host, ip); err != nil {
				return err
			}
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
				return "", fmt.Errorf("refusing to connect to %q: %w", host, err)
			}
			return mapped, nil
		}
	}
	return host, nil
}
