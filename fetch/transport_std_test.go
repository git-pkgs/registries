//go:build !tinygo

package fetch

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/git-pkgs/registries/safehttp"
)

func TestFetcherHonorsProxyEnvironment(t *testing.T) {
	f := NewFetcher()
	defer func() { _ = f.Close() }()

	transport, ok := f.client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("Transport = %T, want *http.Transport", f.client.Transport)
	}
	if transport.Proxy == nil {
		t.Fatal("Transport.Proxy is nil; HTTP_PROXY/HTTPS_PROXY/NO_PROXY env vars would be ignored")
	}
	if transport.ResponseHeaderTimeout == 0 {
		t.Error("Transport.ResponseHeaderTimeout is 0; hung upstreams will only fail at the overall client timeout")
	}
}

// routeFetcherThroughTestProxy starts a forward proxy that answers every
// request itself and makes fetchers created afterwards send their requests
// to it, as HTTP_PROXY would.
func routeFetcherThroughTestProxy(t *testing.T) *atomic.Int32 {
	t.Helper()
	var received atomic.Int32
	forward := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		received.Add(1)
		_, _ = w.Write([]byte("via proxy"))
	}))
	t.Cleanup(forward.Close)
	forwardURL, err := url.Parse(forward.URL)
	if err != nil {
		t.Fatal(err)
	}

	old := proxyFromEnvironment
	proxyFromEnvironment = http.ProxyURL(forwardURL)
	t.Cleanup(func() { proxyFromEnvironment = old })
	return &received
}

func TestFetchThroughForwardProxyChecksDestination(t *testing.T) {
	received := routeFetcherThroughTestProxy(t)
	f := NewFetcher(WithMaxRetries(0))
	defer func() { _ = f.Close() }()

	for _, tt := range []struct {
		url     string
		blocked bool
	}{
		{"http://169.254.169.254/latest/meta-data/", true},
		{"https://169.254.169.254/latest/meta-data/", true},
		{"http://[fe80::1]/", true},
		{"http://0.0.0.0/", true},
		{"http://203.0.113.10/artifact.tgz", false},
	} {
		before := received.Load()
		artifact, err := f.Fetch(context.Background(), tt.url)
		reached := received.Load() > before
		if tt.blocked {
			if err == nil || reached {
				t.Errorf("Fetch %s: err = %v, reached forward proxy = %v; want refused before the forward proxy", tt.url, err, reached)
			}
			if artifact != nil {
				_ = artifact.Body.Close()
			}
			continue
		}
		if err != nil || !reached {
			t.Errorf("Fetch %s: err = %v, reached forward proxy = %v; want it passed to the forward proxy", tt.url, err, reached)
			continue
		}
		body, _ := io.ReadAll(artifact.Body)
		_ = artifact.Body.Close()
		if string(body) != "via proxy" {
			t.Errorf("Fetch %s: body = %q, want the forward proxy's response", tt.url, body)
		}
	}
}

func TestHeadThroughForwardProxyChecksDestination(t *testing.T) {
	received := routeFetcherThroughTestProxy(t)
	f := NewFetcher()
	defer func() { _ = f.Close() }()

	_, _, err := f.Head(context.Background(), "http://169.254.169.254/")
	if err == nil || received.Load() != 0 {
		t.Errorf("Head: err = %v, forward proxy requests = %d; want refused before the forward proxy", err, received.Load())
	}
}

func TestGuardProxyChecksResolvedDestination(t *testing.T) {
	checker := safehttp.NewHostIPChecker(safehttp.Options{})
	hosts := map[string][]string{
		"metadata.example.test": {"169.254.169.254"},
		"mixed.example.test":    {"203.0.113.10", "fe80::1"},
		"public.example.test":   {"203.0.113.10", "2001:db8::10"},
	}
	lookup := func(_ context.Context, host string) ([]string, error) {
		if addrs, ok := hosts[host]; ok {
			return addrs, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	forwardURL := &url.URL{Scheme: "http", Host: "proxy.example.test:3128"}
	guarded := guardProxy(http.ProxyURL(forwardURL), checker.Check, lookup)

	for _, tt := range []struct {
		url     string
		blocked string
	}{
		{"http://metadata.example.test/", "link-local"},
		{"http://mixed.example.test/", "link-local"},
		{"http://169.254.169.254/", "link-local"},
		{"http://2852039166/", "numeric host"},
		{"http://0xa9fea9fe/", "numeric host"},
		{"http://0251.0376.0251.0376/", "numeric host"},
		{"http://169.254.43518/", "numeric host"},
		{"https://１６９.２５４.１６９.２５４/", "link-local"},
		{"http://169。254。169。254/", "link-local"},
		{"http://２８５２０３９１６６/", "numeric host"},
		{"http://a\u0080b.example/", "idna"},
		{"http://public.example.test/", ""},
		{"http://unresolvable.example.test/", ""},
		{"http://bücher.example.test/", ""},
	} {
		req := httptest.NewRequest(http.MethodGet, tt.url, nil)
		proxyURL, err := guarded(req)
		if tt.blocked != "" {
			if err == nil || !strings.Contains(err.Error(), tt.blocked) || proxyURL != nil {
				t.Errorf("%s: proxy = %v, err = %v; want refused as %s", tt.url, proxyURL, err, tt.blocked)
			}
			continue
		}
		if err != nil || proxyURL == nil || *proxyURL != *forwardURL {
			t.Errorf("%s: proxy = %v, err = %v; want %v", tt.url, proxyURL, err, forwardURL)
		}
	}
}

func TestGuardProxyKeepsDirectRequests(t *testing.T) {
	checker := safehttp.NewHostIPChecker(safehttp.Options{})
	lookup := func(context.Context, string) ([]string, error) {
		t.Error("lookup called for a request that is not proxied")
		return nil, nil
	}
	if guardProxy(nil, checker.Check, lookup) != nil {
		t.Error("a transport without a proxy func got one")
	}

	req := httptest.NewRequest(http.MethodGet, "http://169.254.169.254/", nil)
	proxyErr := errors.New("bad proxy config")
	failing := guardProxy(func(*http.Request) (*url.URL, error) { return nil, proxyErr }, checker.Check, lookup)
	if _, err := failing(req); !errors.Is(err, proxyErr) {
		t.Errorf("err = %v, want the proxy func's own error", err)
	}
	direct := guardProxy(func(*http.Request) (*url.URL, error) { return nil, nil }, checker.Check, lookup)
	if proxyURL, err := direct(req); proxyURL != nil || err != nil {
		t.Errorf("direct request: proxy = %v, err = %v; want nil, nil so DialContext checks it", proxyURL, err)
	}
}
