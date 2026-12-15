package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGetJSONWithHeaders(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if r.Header.Get("Accept") != "application/vnd.swift.registry.v1+json" || r.Header.Get("User-Agent") != "registries" {
			t.Errorf("headers = %#v", r.Header)
		}
		if attempts == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Add("Link", `<?page=2>; rel="next"`)
		_, _ = fmt.Fprint(w, `{"ok":true}`)
	}))
	defer server.Close()
	c := DefaultClient()
	c.MaxRetries = 1
	c.BaseDelay = 0
	requestHeaders := http.Header{"Accept": {"application/vnd.swift.registry.v1+json"}}
	var result struct{ OK bool }
	headers, err := c.GetJSONWithHeaders(context.Background(), server.URL, requestHeaders, &result)
	if err != nil || !result.OK || attempts != 2 || headers.Get("Link") == "" {
		t.Fatalf("result = %#v, headers = %#v, attempts = %d, err = %v", result, headers, attempts, err)
	}
	if requestHeaders.Get("User-Agent") != "" {
		t.Fatal("caller headers mutated")
	}
}

func TestGetJSONDefaultHeadersUnchanged(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "application/json" {
			t.Errorf("Accept = %q", r.Header.Get("Accept"))
		}
		_, _ = fmt.Fprint(w, `{}`)
	}))
	defer server.Close()
	var response map[string]any
	if err := DefaultClient().GetJSON(context.Background(), server.URL, &response); err != nil {
		t.Fatal(err)
	}
}

func TestGetJSONWithHeadersFailure(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusServiceUnavailable, http.StatusTooManyRequests} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Version", "1")
				if status == http.StatusTooManyRequests {
					w.Header().Set("Retry-After", "10")
				}
				w.WriteHeader(status)
			}))
			defer server.Close()
			c := DefaultClient()
			c.MaxRetries = 0
			var result any
			headers, err := c.GetJSONWithHeaders(context.Background(), server.URL, nil, &result)
			if err == nil || headers.Get("Content-Version") != "1" {
				t.Errorf("headers = %#v, err = %v", headers, err)
			}
		})
	}
}

func TestGetBodyWithHeaders(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if got := r.Header.Values("Accept"); len(got) != 2 || got[0] != "application/vnd.oci.image.manifest.v1+json" {
			t.Errorf("Accept = %q", got)
		}
		if attempts == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Docker-Content-Digest", "sha256:abc")
		_, _ = fmt.Fprint(w, `{"schemaVersion":2}`)
	}))
	defer server.Close()
	c := DefaultClient()
	c.MaxRetries = 1
	c.BaseDelay = 0
	requestHeaders := http.Header{"Accept": {"application/vnd.oci.image.manifest.v1+json", "application/vnd.oci.image.index.v1+json"}}
	body, headers, err := c.GetBodyWithHeaders(context.Background(), server.URL, requestHeaders)
	if err != nil || string(body) != `{"schemaVersion":2}` || headers.Get("Docker-Content-Digest") != "sha256:abc" || attempts != 2 {
		t.Fatalf("body = %q, headers = %#v, attempts = %d, err = %v", body, headers, attempts, err)
	}
}

func TestGetBodyWithHeadersUnauthorized(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="https://auth.example.test/token"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	body, headers, err := DefaultClient().GetBodyWithHeaders(context.Background(), server.URL, nil)
	var httpErr *HTTPError
	if body != nil || !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusUnauthorized || headers.Get("WWW-Authenticate") == "" {
		t.Errorf("body = %q, headers = %#v, err = %v", body, headers, err)
	}
}

func TestHeadWithHeaders(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if r.Method != http.MethodHead || r.Header.Get("Accept") != "application/vnd.oci.image.manifest.v1+json" {
			t.Errorf("%s with Accept %q", r.Method, r.Header.Get("Accept"))
		}
		switch {
		case attempts == 1:
			w.WriteHeader(http.StatusServiceUnavailable)
		case r.URL.Path == "/private":
			w.Header().Set("WWW-Authenticate", `Bearer realm="https://auth.example.test/token"`)
			w.WriteHeader(http.StatusUnauthorized)
		default:
			w.Header().Set("Docker-Content-Digest", "sha256:abc")
		}
	}))
	defer server.Close()
	c := DefaultClient()
	c.MaxRetries = 1
	c.BaseDelay = 0
	accept := http.Header{"Accept": {"application/vnd.oci.image.manifest.v1+json"}}
	headers, err := c.HeadWithHeaders(context.Background(), server.URL, accept)
	if err != nil || headers.Get("Docker-Content-Digest") != "sha256:abc" || attempts != 2 {
		t.Fatalf("headers = %#v, attempts = %d, err = %v", headers, attempts, err)
	}
	headers, err = c.HeadWithHeaders(context.Background(), server.URL+"/private", accept)
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusUnauthorized || headers.Get("WWW-Authenticate") == "" {
		t.Errorf("headers = %#v, err = %v", headers, err)
	}
}
