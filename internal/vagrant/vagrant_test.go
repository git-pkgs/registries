package vagrant

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/git-pkgs/registries/client"
	"github.com/git-pkgs/registries/internal/core"
)

const (
	sha256Sum = "bb99eecfc7f9e1f7381b824b31cce31256619ee4cdb19e562a0ac4fecbe56df7"
	sha1Sum   = "25ef42c2de0e984ca2486586b587ce542aef8161"
	md5Sum    = "d41d8cd98f00b204e9800998ecf8427e"
)

// boxDocument is shaped like a Vagrant Cloud /api/v2/box response.
const boxDocument = `{
	"tag": "acme/base", "username": "acme", "name": "base", "private": false, "downloads": "1234",
	"created_at": "2024-01-01T00:00:00.000Z", "updated_at": "2024-03-01T00:00:00.000Z",
	"short_description": "A base box", "description_markdown": "# A base box",
	"current_version": {"version": "1.9.0"},
	"versions": [
		{"version": "1.9.0", "status": "active", "description_markdown": "Notes", "created_at": "2024-02-01T10:00:00.5Z", "updated_at": "2024-02-02T00:00:00Z",
		 "release_url": "https://vagrantcloud.com/release",
		 "providers": [
			{"name": "virtualbox", "hosted": true, "hosted_token": "hosted-secret", "original_url": "", "created_at": "2024-02-01T11:00:00Z", "updated_at": "2024-02-01T12:00:00Z",
			 "download_url": "https://example.com/virtualbox/amd64/vagrant.box", "checksum": "` + sha256Sum + `", "checksum_type": "sha256", "architecture": "amd64", "default_architecture": true},
			{"name": "virtualbox", "hosted": false, "original_url": "https://mirror.example.com/arm64.box",
			 "download_url": "https://example.com/virtualbox/arm64/vagrant.box", "checksum": "", "checksum_type": "none", "architecture": "arm64", "default_architecture": false}
		 ]},
		{"version": "1.10.0", "status": "active", "created_at": "2024-03-01T00:00:00Z",
		 "providers": [{"name": "libvirt", "download_url": "https://example.com/libvirt/vagrant.box", "checksum": "` + sha1Sum + `", "checksum_type": "sha1", "architecture": "unknown", "default_architecture": true}]},
		{"version": "2.0.0", "status": "revoked", "providers": []},
		{"version": "3.0.0", "status": "unreleased", "providers": null}
	]}`

// catalogDocument has the fields Vagrant's own box metadata test uses.
const catalogDocument = `{
	"name": "acme/base", "description": "A self-hosted box",
	"versions": [
		{"version": "1.0.0", "providers": [{"name": "virtualbox", "url": "https://example.com/1.0.0.box"}]},
		{"version": "1.1.0", "providers": [{"name": "virtualbox", "url": "https://example.com/1.1.0.box"}, {"name": "vmware", "url": "https://example.com/vmware.box"}]}
	]}`

// server serves documents by path and records the paths requested.
func server(t *testing.T, documents map[string]string) (baseURL string, requests func() []string) {
	t.Helper()
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.RequestURI())
		body, ok := documents[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []string { return seen }
}

func testClient() *core.Client {
	c := core.DefaultClient()
	c.MaxRetries = 0
	return c
}

func numbers(versions []core.Version) string {
	var out []string
	for _, v := range versions {
		out = append(out, v.Number)
	}
	return strings.Join(out, " ")
}

func TestBoxEndpoint(t *testing.T) {
	base, requests := server(t, map[string]string{"/api/v2/box/acme/base": boxDocument})
	reg := New(base+"/", testClient())

	pkg, err := reg.FetchPackage(context.Background(), "acme/base")
	if err != nil {
		t.Fatal(err)
	}
	want := &core.Package{
		Name: "acme/base", Namespace: "acme", Description: "A base box", LatestVersion: "1.10.0", Homepage: base + "/acme/base",
		Metadata: map[string]any{
			"created_at": "2024-01-01T00:00:00.000Z", "updated_at": "2024-03-01T00:00:00.000Z", "private": false, "downloads": int64(1234),
		},
	}
	if !reflect.DeepEqual(pkg, want) {
		t.Errorf("package = %+v, want %+v", pkg, want)
	}
	if got := requests(); len(got) != 1 {
		t.Errorf("requests = %v, want the box endpoint alone", got)
	}

	versions, err := reg.FetchVersions(context.Background(), "acme/base")
	if err != nil {
		t.Fatal(err)
	}
	if got := numbers(versions); got != "3.0.0 2.0.0 1.10.0 1.9.0" {
		t.Fatalf("versions = %s", got)
	}
	if v := versions[0]; v.Status != "unreleased" || v.Metadata["status"] != "unreleased" {
		t.Errorf("unreleased version = %+v", v)
	}
	if v := versions[1]; v.Status != core.StatusYanked || v.Metadata["status"] != "revoked" || !v.PublishedAt.IsZero() {
		t.Errorf("revoked version = %+v", v)
	}
}

func TestSeveralProviders(t *testing.T) {
	base, _ := server(t, map[string]string{"/api/v2/box/acme/base": boxDocument})
	v, err := New(base, testClient()).FetchVersion(context.Background(), "acme/base", "1.9.0")
	if err != nil {
		t.Fatal(err)
	}
	if v.Integrity != "" || v.Artifacts != nil {
		t.Errorf("integrity = %q, artifacts = %+v, want neither chosen", v.Integrity, v.Artifacts)
	}
	if want := time.Date(2024, 2, 1, 10, 0, 0, 5e8, time.UTC); !v.PublishedAt.Equal(want) {
		t.Errorf("PublishedAt = %v, want %v", v.PublishedAt, want)
	}
	want := map[string]any{
		"status": "active", "description": "Notes", "updated_at": "2024-02-02T00:00:00Z",
		"providers": []map[string]any{
			{
				"provider": "virtualbox", "architecture": "amd64", "default_architecture": true, "hosted": true,
				"url":      "https://example.com/virtualbox/amd64/vagrant.box",
				"checksum": sha256Sum, "checksum_type": "sha256", "integrity": "sha256-" + sha256Sum,
				"created_at": "2024-02-01T11:00:00Z", "updated_at": "2024-02-01T12:00:00Z",
			},
			{
				"provider": "virtualbox", "architecture": "arm64", "default_architecture": false, "hosted": false,
				"url": "https://example.com/virtualbox/arm64/vagrant.box", "original_url": "https://mirror.example.com/arm64.box",
				"checksum_type": "none",
			},
		},
	}
	if !reflect.DeepEqual(v.Metadata, want) {
		t.Errorf("metadata = %+v\nwant %+v", v.Metadata, want)
	}
}

func TestSingleProvider(t *testing.T) {
	base, _ := server(t, map[string]string{"/api/v2/box/acme/base": boxDocument})
	v, err := New(base, testClient()).FetchVersion(context.Background(), "acme/base", "1.10.0")
	if err != nil {
		t.Fatal(err)
	}
	want := []core.Artifact{{
		URL: "https://example.com/libvirt/vagrant.box", Filename: "vagrant.box", Integrity: "sha1-" + sha1Sum,
		Metadata: map[string]any{"provider": "libvirt", "arch": "unknown"},
	}}
	if v.Integrity != "sha1-"+sha1Sum || !reflect.DeepEqual(v.Artifacts, want) {
		t.Errorf("integrity = %q, artifacts = %+v, want %+v", v.Integrity, v.Artifacts, want)
	}
}

func TestCatalogs(t *testing.T) {
	for name, tt := range map[string]struct {
		path, base string
		requests   []string
	}{
		"fallback endpoint":     {"/api/v2/vagrant/acme/base", "", []string{"/api/v2/box/acme/base", "/api/v2/vagrant/acme/base"}},
		"server under a path":   {"/tools/api/v2/vagrant/acme/base", "/tools/", []string{"/tools/api/v2/box/acme/base", "/tools/api/v2/vagrant/acme/base"}},
		"exact URL":             {"/boxes/metadata.json", "/boxes/metadata.json", []string{"/boxes/metadata.json"}},
		"exact, no extension":   {"/api/vagrant/local/base", "/api/vagrant/local/base", []string{"/api/vagrant/local/base"}},
		"exact, only a query":   {"/", "/?box=base", []string{"/?box=base"}},
		"exact, path and query": {"/boxes/", "/boxes/?box=base", []string{"/boxes/?box=base"}},
	} {
		t.Run(name, func(t *testing.T) {
			base, requests := server(t, map[string]string{tt.path: catalogDocument})
			reg := New(base+tt.base, testClient())
			versions, err := reg.FetchVersions(context.Background(), "acme/base")
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(requests(), tt.requests) {
				t.Errorf("requests = %v, want %v", requests(), tt.requests)
			}
			if numbers(versions) != "1.1.0 1.0.0" || versions[0].Artifacts != nil || len(versions[1].Artifacts) != 1 {
				t.Fatalf("versions = %+v", versions)
			}
			for _, v := range versions {
				if !v.PublishedAt.IsZero() || v.Status != core.StatusNone {
					t.Errorf("version = %+v, want no time or status", v)
				}
			}
			// default_architecture stays absent, which is how Vagrant tells a
			// legacy catalog.
			want := []map[string]any{{"provider": "virtualbox", "architecture": "unknown", "url": "https://example.com/1.0.0.box"}}
			if got := versions[1].Metadata["providers"]; !reflect.DeepEqual(got, want) {
				t.Errorf("providers = %v, want %v", got, want)
			}
			pkg, err := reg.FetchPackage(context.Background(), "acme/base")
			if err != nil || pkg.Description != "A self-hosted box" || pkg.LatestVersion != "1.1.0" || len(pkg.Metadata) != 0 {
				t.Errorf("package = %+v, %v", pkg, err)
			}
		})
	}
}

func TestNotFound(t *testing.T) {
	base, requests := server(t, map[string]string{"/api/v2/box/acme/base": boxDocument, "/base.json": catalogDocument})
	for _, tt := range []struct{ base, name, version string }{
		{base, "acme/missing", ""},
		{base, "acme/base", "9.9.9"},
		{base + "/base.json", "acme/other", ""}, // the catalog is for acme/base
		{base + "/missing.json", "acme/base", ""},
	} {
		reg := New(tt.base, testClient())
		var err error
		if tt.version == "" {
			_, err = reg.FetchVersions(context.Background(), tt.name)
		} else {
			_, err = reg.FetchVersion(context.Background(), tt.name, tt.version)
		}
		var notFound *core.NotFoundError
		if !errors.As(err, &notFound) || notFound.Name != tt.name || notFound.Version != tt.version {
			t.Errorf("%+v: err = %v", tt, err)
		}
	}

	before := len(requests())
	for _, name := range []string{"", "base", "/base", "acme/", "acme/base/extra", "../base", "acme/.."} {
		var notFound *core.NotFoundError
		if _, err := New(base, testClient()).FetchPackage(context.Background(), name); !errors.As(err, &notFound) {
			t.Errorf("name %q: err = %v", name, err)
		}
	}
	if len(requests()) != before {
		t.Errorf("invalid names were requested: %v", requests()[before:])
	}
}

func TestNameIsEscaped(t *testing.T) {
	base, requests := server(t, nil)
	_, _ = New(base, testClient()).FetchPackage(context.Background(), "a?b/c#d")
	if got := requests(); len(got) != 2 || got[0] != "/api/v2/box/a%3Fb/c%23d" {
		t.Errorf("requests = %v", got)
	}
}

func TestServerErrorsDoNotFallBack(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusInternalServerError} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/api/v2/box/") {
				w.WriteHeader(status)
				return
			}
			_, _ = w.Write([]byte(catalogDocument))
		}))
		_, err := New(srv.URL, testClient()).FetchPackage(context.Background(), "acme/base")
		srv.Close()
		var httpErr *core.HTTPError
		if !errors.As(err, &httpErr) || httpErr.StatusCode != status {
			t.Errorf("status %d: err = %v", status, err)
		}
	}
}

func TestMalformedResponses(t *testing.T) {
	for _, body := range []string{"", "<html></html>", "[]", "{}", `{"message": "hello"}`, `{"name": "acme/base", "versions": {}}`} {
		base, _ := server(t, map[string]string{"/base.json": body})
		_, err := New(base+"/base.json", testClient()).FetchPackage(context.Background(), "acme/base")
		var notFound *core.NotFoundError
		if err == nil || errors.As(err, &notFound) {
			t.Errorf("body %q: err = %v, want a decoding error", body, err)
		}
	}
}

func TestInvalidBaseURL(t *testing.T) {
	for _, base := range []string{"vagrantcloud.com", "/boxes/base.json", "file:///boxes/base.json", "user:secret@example.com", "https://user:secret@example.com:port"} {
		_, err := New(base, testClient()).FetchPackage(context.Background(), "acme/base")
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("base %q: err = %v", base, err)
		}
	}
}

func TestLatestVersion(t *testing.T) {
	for want, versions := range map[string][]versionResponse{
		"":           nil,
		"20240101.0": {{Version: "20231231.5"}, {Version: "20240101.0"}, {Version: "20230101.9"}},
		"1.10":       {{Version: "1.9", Status: "active"}, {Version: "1.10", Status: "active"}, {Version: "1.11", Status: "revoked"}},
		"1.0.0":      {{Version: "1.0.0.rc1"}, {Version: "1.0.0"}},
	} {
		if got := latestVersion(versions); got != want {
			t.Errorf("latestVersion(%+v) = %q, want %q", versions, got, want)
		}
	}
	if got := latestVersion([]versionResponse{{Version: "1.0", Status: "revoked"}}); got != "" {
		t.Errorf("only revoked versions: latest = %q", got)
	}
}

func TestChecksums(t *testing.T) {
	for _, tt := range []struct{ kind, sum, want string }{
		{"md5", md5Sum, "md5-" + md5Sum},
		{"sha1", sha1Sum, "sha1-" + sha1Sum},
		{"sha256", sha256Sum, "sha256-" + sha256Sum},
		{"SHA256", strings.ToUpper(sha256Sum), "sha256-" + sha256Sum},
		{"sha384", strings.Repeat("ab", 48), "sha384-" + strings.Repeat("ab", 48)},
		{"sha512", strings.Repeat("ab", 64), "sha512-" + strings.Repeat("ab", 64)},
		{"none", "", ""},
		{"none", md5Sum, ""},
		{"", "", ""},
		{"", sha256Sum, ""},
		{"sha256", "", ""},
		{"sha256", sha1Sum, ""},
		{"sha256", "not hex", ""},
		{"crc32", "00000000", ""},
	} {
		if got := (providerResponse{ChecksumType: tt.kind, Checksum: tt.sum}).integrity(); got != tt.want {
			t.Errorf("%s %q = %q, want %q", tt.kind, tt.sum, got, tt.want)
		}
	}
}

func TestArtifactURLs(t *testing.T) {
	for raw, filename := range map[string]string{
		"https://example.com/a/base.box?x=1": "base.box",
		"https://example.com":                "",
		"http://example.com/base.box":        "base.box",
	} {
		artifacts := providerResponse{URL: raw}.artifacts()
		if len(artifacts) != 1 || artifacts[0].URL != raw || artifacts[0].Filename != filename {
			t.Errorf("%s: artifacts = %+v", raw, artifacts)
		}
	}
	for _, raw := range []string{"", "base.box", "file:///boxes/base.box", "https://example.com/%zz"} {
		if artifacts := (providerResponse{URL: raw}).artifacts(); artifacts != nil {
			t.Errorf("%q: artifacts = %+v, want none", raw, artifacts)
		}
	}
}

type tokenTransport struct{}

func (tokenTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer secret")
	return http.DefaultTransport.RoundTrip(req)
}

func TestPrivateCatalog(t *testing.T) {
	const document = `{"name": "acme/base", "versions": [{"version": "1.0", "providers": [
		{"name": "virtualbox", "url": "https://user:secret@example.com/base.box?a=1&access_token=secret&b=2", "original_url": "https://example.com/?access%5Ftoken=secret"}]}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("Authorization") != "Bearer secret":
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/api/v2/box/acme/base":
			http.Redirect(w, r, "/moved", http.StatusFound)
		default:
			_, _ = w.Write([]byte(document))
		}
	}))
	defer srv.Close()

	c := testClient()
	c.HTTPClient = &http.Client{Transport: tokenTransport{}}
	base := strings.Replace(srv.URL, "http://", "http://user:secret@", 1)
	reg := New(base, c)

	pkg, err := reg.FetchPackage(context.Background(), "acme/base")
	if err != nil {
		t.Fatal(err)
	}
	v, err := reg.FetchVersion(context.Background(), "acme/base", "1.0")
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://example.com/base.box?a=1&b=2"; v.Artifacts[0].URL != want {
		t.Errorf("URL = %q, want %q", v.Artifacts[0].URL, want)
	}
	if want := srv.URL + "/acme/base"; pkg.Homepage != want {
		t.Errorf("Homepage = %q, want %q", pkg.Homepage, want)
	}
	if all := fmt.Sprintf("%+v %+v %v", pkg, v, core.BuildURLs(reg.URLs(), "acme/base", "1.0")); strings.Contains(all, "secret") {
		t.Errorf("credentials returned: %s", all)
	}

	if _, err := New(srv.URL, testClient()).FetchPackage(context.Background(), "acme/base"); err == nil {
		t.Error("a request without the token succeeded")
	}
}

func TestErrorsHideCredentials(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/forbidden":
			w.WriteHeader(http.StatusForbidden)
		case "/large":
			_, _ = w.Write([]byte(catalogDocument))
		case "/loop":
			http.Redirect(w, r, r.URL.String(), http.StatusFound)
		}
	}))
	defer srv.Close()
	closed := httptest.NewServer(nil)
	closed.Close()

	var httpErr *core.HTTPError
	var urlErr *url.Error
	for _, tt := range []struct {
		base, path string
		match      func(error) bool
	}{
		{srv.URL, "/forbidden", func(err error) bool {
			return errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusForbidden && !strings.Contains(httpErr.URL, "secret")
		}},
		{srv.URL, "/large", func(err error) bool { return errors.Is(err, client.ErrResponseTooLarge) }},
		{srv.URL, "/loop", func(err error) bool { return errors.As(err, &urlErr) && !strings.Contains(urlErr.URL, "secret") }},
		{closed.URL, "/base.json", func(err error) bool { return errors.As(err, &urlErr) && !strings.Contains(urlErr.URL, "secret") }},
	} {
		c := testClient()
		c.MaxResponseSize = 10
		base := strings.Replace(tt.base, "http://", "http://secret:secret@", 1) + tt.path + "?access_token=secret"
		_, err := New(base, c).FetchPackage(context.Background(), "acme/base")
		if err == nil || !tt.match(err) || strings.Contains(err.Error(), "secret") || !strings.Contains(err.Error(), tt.path) {
			t.Errorf("%s: err = %v", tt.path, err)
		}
	}
}

func TestFetchLatestVersion(t *testing.T) {
	for status, want := range map[string]string{"": "1.0", "active": "1.0", "revoked": "", "unreleased": ""} {
		base, _ := server(t, map[string]string{"/api/v2/box/acme/base": `{"tag": "acme/base", "versions": [{"version": "1.0", "status": "` + status + `"}]}`})
		latest, err := core.FetchLatestVersion(context.Background(), New(base, testClient()), "acme/base")
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		if latest != nil {
			got = latest.Number
		}
		if got != want {
			t.Errorf("status %q: latest = %q, want %q", status, got, want)
		}
	}
}

func TestURLs(t *testing.T) {
	reg := New("", nil)
	if reg.Ecosystem() != "vagrant" {
		t.Errorf("Ecosystem = %q", reg.Ecosystem())
	}
	u := reg.URLs()
	exact := New("https://example.com/base.json", nil).URLs()
	for _, tt := range [][2]string{
		{u.Registry("bento/ubuntu-24.04", ""), "https://vagrantcloud.com/bento/ubuntu-24.04"},
		{u.Registry("bento/ubuntu-24.04", "1.0"), "https://vagrantcloud.com/bento/boxes/ubuntu-24.04/versions/1.0"},
		{u.Documentation("bento/ubuntu-24.04", ""), "https://vagrantcloud.com/bento/ubuntu-24.04"},
		{u.Registry("../x", ""), ""},
		{u.Download("bento/ubuntu-24.04", "1.0"), ""},
		{u.PURL("bento/ubuntu-24.04", "1.0"), ""},
		{exact.Registry("acme/base", ""), ""},
	} {
		if tt[0] != tt[1] {
			t.Errorf("got %q, want %q", tt[0], tt[1])
		}
	}
}

func TestNoDependenciesOrMaintainers(t *testing.T) {
	reg := New("", nil)
	if deps, err := reg.FetchDependencies(context.Background(), "acme/base", "1.0"); err != nil || len(deps) != 0 {
		t.Errorf("dependencies = %v, %v", deps, err)
	}
	if maintainers, err := reg.FetchMaintainers(context.Background(), "acme/base"); err != nil || len(maintainers) != 0 {
		t.Errorf("maintainers = %v, %v", maintainers, err)
	}
}
