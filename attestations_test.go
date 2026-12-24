package registries_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/git-pkgs/registries"
)

func purlFor(typ, name, version, server string) string {
	return "pkg:" + typ + "/" + name + "@" + version + "?repository_url=" + url.QueryEscape(server)
}

func TestNPMAttestationDiscoveryAndFetch(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/@scope/demo":
			_, _ = w.Write([]byte(`{"versions":{
				"1.0.0":{"dist":{"integrity":"sha512-abc","tarball":"` + server.URL + `/@scope/demo/-/demo-1.0.0.tgz",
					"attestations":{"url":"` + server.URL + `/-/npm/v1/attestations/@scope/demo@1.0.0",
					"provenance":{"predicateType":"https://slsa.dev/provenance/v1"}}}},
				"2.0.0":{"dist":{"integrity":"sha512-def","tarball":"` + server.URL + `/@scope/demo/-/demo-2.0.0.tgz"}}}}`))
		case "/-/npm/v1/attestations/@scope/demo@1.0.0":
			_, _ = w.Write([]byte(`{"attestations":[
				{"predicateType":"https://github.com/npm/attestation/tree/main/specs/publish/v0.1","bundle":{"n":1}},
				{"predicateType":"https://slsa.dev/provenance/v1","bundle":{"n":2}}]}`))
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	client := registries.DefaultClient()
	ctx := context.Background()

	refs, err := registries.DiscoverAttestationsFromPURL(ctx, purlFor("npm", "@scope/demo", "1.0.0", server.URL), client)
	if err != nil {
		t.Fatal(err)
	}
	want := []registries.AttestationRef{{
		Kind:          registries.AttestationKindNPM,
		Filename:      "demo-1.0.0.tgz",
		Integrity:     "sha512-abc",
		URL:           server.URL + "/-/npm/v1/attestations/@scope/demo@1.0.0",
		PredicateType: "https://slsa.dev/provenance/v1",
	}}
	if !reflect.DeepEqual(refs, want) {
		t.Fatalf("got %+v\nwant %+v", refs, want)
	}

	evidence, err := registries.FetchAttestation(ctx, refs[0], client)
	if err != nil {
		t.Fatal(err)
	}
	if len(evidence.Bundles) != 2 {
		t.Fatalf("kept %d bundles, want both", len(evidence.Bundles))
	}
	if !strings.Contains(string(evidence.Raw), `"n":2`) || evidence.Ref.Filename != "demo-1.0.0.tgz" {
		t.Fatalf("raw response or reference not kept: %+v", evidence)
	}

	none, err := registries.DiscoverAttestationsFromPURL(ctx, purlFor("npm", "@scope/demo", "2.0.0", server.URL), client)
	if err != nil || none == nil || len(none) != 0 {
		t.Fatalf("no advertised evidence must be an empty result, got %v, %v", none, err)
	}
}

func pypiServer(t *testing.T, provenance *atomic.Bool) *httptest.Server {
	t.Helper()
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pypi/demo-pkg/1.0/json":
			_, _ = w.Write([]byte(`{"urls":[{"filename":"demo_pkg-1.0-py3-none-any.whl"},{"filename":"demo_pkg-1.0.tar.gz"}]}`))
		case "/simple/demo-pkg/":
			if got := r.Header.Get("Accept"); !strings.Contains(got, "application/vnd.pypi.simple.v1+json") {
				t.Errorf("Accept = %q", got)
			}
			wheelProvenance := server.URL + "/integrity/demo-pkg/1.0/demo_pkg-1.0-py3-none-any.whl/provenance"
			sdistProvenance := ""
			if provenance != nil && provenance.Load() {
				sdistProvenance = server.URL + "/integrity/demo-pkg/1.0/demo_pkg-1.0.tar.gz/provenance"
			}
			_, _ = w.Write([]byte(`{"files":[
				{"filename":"demo_pkg-0.9-py3-none-any.whl","hashes":{"sha256":"old"},"provenance":"` + server.URL + `/other"},
				{"filename":"demo_pkg-1.0-py3-none-any.whl","hashes":{"sha256":"aaa"},"provenance":"` + wheelProvenance + `"},
				{"filename":"demo_pkg-1.0.tar.gz","hashes":{"sha256":"bbb"},"provenance":"` + sdistProvenance + `"}]}`))
		case "/integrity/demo-pkg/1.0/demo_pkg-1.0-py3-none-any.whl/provenance":
			_, _ = w.Write([]byte(`{"version":1,"attestation_bundles":[{"publisher":{"kind":"GitHub"},"attestations":[{}]},{"publisher":{"kind":"Other"},"attestations":[{}]}]}`))
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	return server
}

func TestPyPIAttestationDiscoveryPerFileAndRefresh(t *testing.T) {
	var published atomic.Bool
	server := pypiServer(t, &published)
	defer server.Close()
	client := registries.DefaultClient()
	ctx := context.Background()
	purl := purlFor("pypi", "demo-pkg", "1.0", server.URL)

	refs, err := registries.DiscoverAttestationsFromPURL(ctx, purl, client)
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 1 || refs[0].Filename != "demo_pkg-1.0-py3-none-any.whl" || refs[0].Integrity != "sha256-aaa" ||
		refs[0].Kind != registries.AttestationKindPyPI {
		t.Fatalf("only the wheel of 1.0 advertises provenance, got %+v", refs)
	}

	published.Store(true) // PEP 740: provenance can be added after publication
	refs, err = registries.DiscoverAttestationsFromPURL(ctx, purl, client)
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 2 {
		t.Fatalf("refresh should find the sdist provenance, got %+v", refs)
	}

	evidence, err := registries.FetchAttestation(ctx, refs[0], client)
	if err != nil {
		t.Fatal(err)
	}
	if len(evidence.Bundles) != 2 {
		t.Fatalf("kept %d bundles, want both", len(evidence.Bundles))
	}
}

func TestAttestationDiscoveryErrors(t *testing.T) {
	ctx := context.Background()
	client := registries.DefaultClient()

	t.Run("unsupported ecosystem", func(t *testing.T) {
		_, err := registries.DiscoverAttestationsFromPURL(ctx, "pkg:cargo/serde@1.0.0", client)
		if !errors.Is(err, registries.ErrAttestationsUnsupported) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("unsupported ecosystem with no registry URL", func(t *testing.T) {
		for _, purl := range []string{"pkg:deb/debian/curl@7.88.1", "pkg:apk/alpine/curl@8.0.0", "pkg:rpm/fedora/curl@8.0.0", "pkg:helm/nginx@1.0.0", "pkg:oci/nginx@1.0.0"} {
			if _, err := registries.DiscoverAttestationsFromPURL(ctx, purl, client); !errors.Is(err, registries.ErrAttestationsUnsupported) {
				t.Errorf("%s: got %v, want ErrAttestationsUnsupported", purl, err)
			}
		}
	})
	t.Run("no version", func(t *testing.T) {
		if _, err := registries.DiscoverAttestationsFromPURL(ctx, "pkg:pypi/demo-pkg", client); err == nil {
			t.Fatal("want an error")
		}
	})
	for _, tc := range []struct {
		name   string
		status int
	}{{"unknown release", http.StatusNotFound}, {"request failure", http.StatusForbidden}} {
		t.Run("pypi "+tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
			}))
			defer server.Close()
			refs, err := registries.DiscoverAttestationsFromPURL(ctx, purlFor("pypi", "demo-pkg", "1.0", server.URL), client)
			if err == nil || refs != nil {
				t.Fatalf("a failed request must not look like no evidence, got %v, %v", refs, err)
			}
			var notFound *registries.NotFoundError
			if got := errors.As(err, &notFound); got != (tc.status == http.StatusNotFound) {
				t.Fatalf("not-found = %v for %v", got, err)
			}
		})
	}
	t.Run("pypi simple index failure", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/simple/") {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_, _ = w.Write([]byte(`{"urls":[{"filename":"demo_pkg-1.0.tar.gz"}]}`))
		}))
		defer server.Close()
		if refs, err := registries.DiscoverAttestationsFromPURL(ctx, purlFor("pypi", "demo-pkg", "1.0", server.URL), client); err == nil {
			t.Fatalf("want an error, got %v", refs)
		}
	})
	t.Run("fetch failure and bad kind", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer server.Close()
		ref := registries.AttestationRef{Kind: registries.AttestationKindNPM, URL: server.URL}
		if _, err := registries.FetchAttestation(ctx, ref, client); err == nil {
			t.Fatal("want an error")
		}
		ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("an unknown kind must be rejected before any request, got %s", r.URL.Path)
			_, _ = w.Write([]byte(`{}`))
		}))
		defer ok.Close()
		if _, err := registries.FetchAttestation(ctx, registries.AttestationRef{Kind: "x", URL: ok.URL}, client); err == nil {
			t.Fatal("want an error for an unknown kind")
		}
	})
	t.Run("nil client uses the default client", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"attestations":[{"predicateType":"p"}]}`))
		}))
		defer server.Close()
		evidence, err := registries.FetchAttestation(ctx, registries.AttestationRef{Kind: registries.AttestationKindNPM, URL: server.URL}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(evidence.Bundles) != 1 {
			t.Errorf("bundles = %d, want 1", len(evidence.Bundles))
		}
	})
}

func TestPyPIAttestationDiscoveryStreamsIndexLargerThanResponseLimit(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pypi/big/1.0/json":
			_, _ = w.Write([]byte(`{"urls":[{"filename":"big-1.0.tar.gz"},{"filename":"big-1.0-py3-none-any.whl"}]}`))
		case "/simple/big/":
			var b strings.Builder
			b.WriteString(`{"meta":{"api-version":"1.0"},"name":"big","files":[`)
			for i := 0; i < 400; i++ {
				fmt.Fprintf(&b, `{"filename":"big-0.%d.tar.gz","url":"https://example.invalid/%d","hashes":{"sha256":"aa"},"provenance":"https://example.invalid/p/%d"},`, i, i, i)
			}
			fmt.Fprintf(&b, `{"filename":"big-1.0.tar.gz","hashes":{"sha256":"bb"},"provenance":"%s/p/sdist"},`, server.URL)
			fmt.Fprintf(&b, `{"filename":"big-1.0-py3-none-any.whl","hashes":{"sha256":"cc"},"provenance":"%s/p/wheel"}`, server.URL)
			b.WriteString(`],"versions":["1.0"]}`)
			_, _ = w.Write([]byte(b.String()))
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	client := registries.NewClient(registries.WithMaxResponseSize(4096))
	refs, err := registries.DiscoverAttestationsFromPURL(context.Background(), purlFor("pypi", "big", "1.0", server.URL), client)
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 2 || refs[0].Filename != "big-1.0.tar.gz" || refs[1].Filename != "big-1.0-py3-none-any.whl" {
		t.Fatalf("refs = %+v, want the sdist and the wheel", refs)
	}
	if refs[0].Integrity != "sha256-bb" || refs[1].URL != server.URL+"/p/wheel" {
		t.Errorf("refs = %+v", refs)
	}
}

func TestPyPIAttestationDiscoveryChecksIndexShapes(t *testing.T) {
	for name, tc := range map[string]struct {
		index   string
		urls    string
		wantErr bool
	}{
		"empty files":       {`{"files":[]}`, `{"urls":[{"filename":"x-1.0.tar.gz"}]}`, false},
		"no files key":      {`{"name":"x"}`, `{"urls":[{"filename":"x-1.0.tar.gz"}]}`, true},
		"null files":        {`{"files":null,"name":"x"}`, `{"urls":[{"filename":"x-1.0.tar.gz"}]}`, true},
		"files is object":   {`{"files":{}}`, `{"urls":[{"filename":"x-1.0.tar.gz"}]}`, true},
		"files is scalar":   {`{"files":"x"}`, `{"urls":[{"filename":"x-1.0.tar.gz"}]}`, true},
		"empty object":      {`{}`, `{"urls":[{"filename":"x-1.0.tar.gz"}]}`, true},
		"empty urls":        {`{"files":[]}`, `{"urls":[]}`, false},
		"no urls key":       {`{"files":[]}`, `{"info":{}}`, true},
		"null urls":         {`{"files":[]}`, `{"urls":null}`, true},
		"urls is an object": {`{"files":[]}`, `{"urls":{}}`, true},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/simple/") {
					_, _ = w.Write([]byte(tc.index))
					return
				}
				_, _ = w.Write([]byte(tc.urls))
			}))
			defer server.Close()
			refs, err := registries.DiscoverAttestationsFromPURL(context.Background(), purlFor("pypi", "x", "1.0", server.URL), registries.DefaultClient())
			if tc.wantErr {
				if err == nil {
					t.Errorf("refs = %#v, want an error", refs)
				}
				return
			}
			if err != nil || refs == nil || len(refs) != 0 {
				t.Errorf("refs = %#v, err = %v, want an empty non-nil slice", refs, err)
			}
		})
	}
}

func TestPyPIAttestationNameNormalizationAndDigestFallback(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pypi/demo-pkg/1.0/json":
			_, _ = w.Write([]byte(`{"urls":[{"filename":"demo_pkg-1.0.tar.gz"}]}`))
		case "/simple/demo-pkg/":
			_, _ = w.Write([]byte(`{"files":[{"filename":"demo_pkg-1.0.tar.gz","hashes":{"sha512":"zzz","blake2b":"bbb"},"provenance":"` + server.URL + `/p"}]}`))
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	refs, err := registries.DiscoverAttestationsFromPURL(context.Background(),
		purlFor("pypi", "demo__pkg", "1.0", server.URL), registries.DefaultClient())
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 1 || refs[0].Integrity != "blake2b-bbb" {
		t.Fatalf("want the first published digest when sha256 is absent, got %+v", refs)
	}
}

func TestFetchAttestationRequiresTheEvidenceArray(t *testing.T) {
	for _, tc := range []struct{ name, kind, body string }{
		{"pypi missing", registries.AttestationKindPyPI, `{"version":1}`},
		{"pypi null", registries.AttestationKindPyPI, `{"attestation_bundles":null}`},
		{"npm missing", registries.AttestationKindNPM, `{}`},
		{"npm not an array", registries.AttestationKindNPM, `{"attestations":{}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			ref := registries.AttestationRef{Kind: tc.kind, URL: server.URL}
			if ev, err := registries.FetchAttestation(context.Background(), ref, registries.DefaultClient()); err == nil {
				t.Fatalf("want an error, got %+v", ev)
			}
		})
	}
	t.Run("empty array is valid", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"attestation_bundles":[]}`))
		}))
		defer server.Close()
		ev, err := registries.FetchAttestation(context.Background(),
			registries.AttestationRef{Kind: registries.AttestationKindPyPI, URL: server.URL}, registries.DefaultClient())
		if err != nil || len(ev.Bundles) != 0 {
			t.Fatalf("got %+v, %v", ev, err)
		}
	})
}
