package chef

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/git-pkgs/registries/client"
	"github.com/git-pkgs/registries/internal/core"
)

// supermarket is a fake Supermarket server. Documents are served by exact
// escaped path; anything else is a 404 in Supermarket's error format.
type supermarket struct {
	t        *testing.T
	srv      *httptest.Server
	mu       sync.Mutex
	docs     map[string]string
	universe string
	requests []string
}

func newSupermarket(t *testing.T) *supermarket {
	t.Helper()
	s := &supermarket{t: t, docs: map[string]string{}}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *supermarket) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests = append(s.requests, r.URL.EscapedPath())
	body, ok := s.docs[r.URL.EscapedPath()]
	if r.URL.Path == "/universe" {
		body, ok = s.universe, s.universe != ""
	}
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error_messages":["Resource does not exist."],"error_code":"NOT_FOUND"}`))
		return
	}
	_, _ = w.Write([]byte(strings.ReplaceAll(body, "{{base}}", s.srv.URL)))
}

func (s *supermarket) count(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, p := range s.requests {
		if p == path {
			n++
		}
	}
	return n
}

func (s *supermarket) registry() *Registry {
	return New(s.srv.URL, core.NewClient(core.WithMaxRetries(0)))
}

const nginxCookbook = `{
	"name": "nginx",
	"maintainer": "sous-chefs",
	"description": "Installs and configures nginx",
	"category": "Web Servers",
	"latest_version": "{{base}}/api/v1/cookbooks/nginx/versions/12.3.4",
	"external_url": "https://github.com/sous-chefs/nginx",
	"source_url": "https://github.com/sous-chefs/nginx",
	"issues_url": "https://github.com/sous-chefs/nginx/issues",
	"average_rating": null,
	"created_at": "2009-10-25T23:52:41.000Z",
	"updated_at": "2026-09-14T15:40:51.688Z",
	"up_for_adoption": false,
	"deprecated": false,
	"versions": [
		"{{base}}/api/v1/cookbooks/nginx/versions/12.3.4",
		"{{base}}/api/v1/cookbooks/nginx/versions/12.0.0",
		"{{base}}/api/v1/cookbooks/nginx/versions/0.1.1%0A"
	],
	"metrics": {"downloads": {"total": 1234, "versions": {"12.3.4": 1000}}, "followers": 63, "collaborators": 2}
}`

const nginx1234 = `{
	"license": "Apache-2.0",
	"tarball_file_size": 26167,
	"version": "12.3.4",
	"published_at": "2026-09-14T15:40:51Z",
	"average_rating": null,
	"cookbook": "{{base}}/api/v1/cookbooks/nginx",
	"file": "{{base}}/api/v1/cookbooks/nginx/versions/12.3.4/download",
	"quality_metrics": [{"name": "Cookstyle", "failed": true, "feedback": "1 offense"}],
	"supports": {"ubuntu": ">= 20.04", "debian": ">= 0.0.0"},
	"dependencies": {"ohai": ">= 5.0", "nginx": ">= 0.0.0", "apt": "~> 7.0"}
}`

const nginx1200 = `{
	"license": "Apache 2.0",
	"tarball_file_size": 20000,
	"version": "12.0.0",
	"published_at": "2021-05-07T19:40:08Z",
	"cookbook": "{{base}}/api/v1/cookbooks/nginx",
	"file": "{{base}}/api/v1/cookbooks/nginx/versions/12.0.0/download",
	"supports": {}
}`

func nginxServer(t *testing.T) *supermarket {
	t.Helper()
	s := newSupermarket(t)
	s.docs["/api/v1/cookbooks/nginx"] = nginxCookbook
	s.docs["/api/v1/cookbooks/nginx/versions/12.3.4"] = nginx1234
	s.docs["/api/v1/cookbooks/nginx/versions/12.0.0"] = nginx1200
	return s
}

func TestFetchPackage(t *testing.T) {
	s := nginxServer(t)
	pkg, err := s.registry().FetchPackage(context.Background(), "nginx")
	if err != nil {
		t.Fatalf("FetchPackage: %v", err)
	}
	if pkg.Name != "nginx" || pkg.Description != "Installs and configures nginx" {
		t.Errorf("name/description = %q/%q", pkg.Name, pkg.Description)
	}
	if pkg.Repository != "https://github.com/sous-chefs/nginx" {
		t.Errorf("Repository = %q", pkg.Repository)
	}
	if pkg.LatestVersion != "12.3.4" {
		t.Errorf("LatestVersion = %q", pkg.LatestVersion)
	}
	wantMaintainers := []core.Maintainer{{Login: "sous-chefs", URL: s.srv.URL + "/users/sous-chefs", Role: "owner"}}
	if !reflect.DeepEqual(pkg.Maintainers, wantMaintainers) {
		t.Errorf("Maintainers = %+v", pkg.Maintainers)
	}
	want := map[string]any{
		"deprecated":      false,
		"category":        "Web Servers",
		"issues_url":      "https://github.com/sous-chefs/nginx/issues",
		"created_at":      "2009-10-25T23:52:41.000Z",
		"updated_at":      "2026-09-14T15:40:51.688Z",
		"up_for_adoption": false,
		"downloads":       int64(1234),
		"followers":       int64(63),
		"collaborators":   int64(2),
	}
	if !reflect.DeepEqual(pkg.Metadata, want) {
		t.Errorf("Metadata = %#v\nwant %#v", pkg.Metadata, want)
	}
	if n := s.count("/universe"); n != 0 {
		t.Errorf("FetchPackage read the universe %d times", n)
	}
}

func TestFetchVersions(t *testing.T) {
	s := nginxServer(t)
	versions, err := s.registry().FetchVersions(context.Background(), "nginx")
	if err != nil {
		t.Fatalf("FetchVersions: %v", err)
	}
	var numbers []string
	for _, v := range versions {
		numbers = append(numbers, v.Number)
	}
	// Supermarket's order is kept. A version published with a trailing
	// newline keeps it even though its own route can't serve it.
	if want := []string{"12.3.4", "12.0.0", "0.1.1\n"}; !reflect.DeepEqual(numbers, want) {
		t.Fatalf("versions = %q, want %q", numbers, want)
	}

	v := versions[0]
	if v.Licenses != "Apache-2.0" || !v.PublishedAt.Equal(time.Date(2026, 9, 14, 15, 40, 51, 0, time.UTC)) {
		t.Errorf("license/published = %q/%v", v.Licenses, v.PublishedAt)
	}
	wantArtifacts := []core.Artifact{{URL: s.srv.URL + "/api/v1/cookbooks/nginx/versions/12.3.4/download", Size: 26167}}
	if !reflect.DeepEqual(v.Artifacts, wantArtifacts) {
		t.Errorf("Artifacts = %+v", v.Artifacts)
	}
	if v.Status != core.StatusNone {
		t.Errorf("Status = %q", v.Status)
	}
	if got := v.Metadata["supports"]; !reflect.DeepEqual(got, map[string]string{"ubuntu": ">= 20.04", "debian": ">= 0.0.0"}) {
		t.Errorf("supports = %#v", got)
	}
	wantMetrics := []map[string]any{{"name": "Cookstyle", "failed": true, "feedback": "1 offense"}}
	if got := v.Metadata["quality_metrics"]; !reflect.DeepEqual(got, wantMetrics) {
		t.Errorf("quality_metrics = %#v", got)
	}
	if got := v.Metadata["url"]; got != s.srv.URL+"/api/v1/cookbooks/nginx/versions/12.3.4" {
		t.Errorf("url = %v", got)
	}

	if _, ok := versions[1].Metadata["supports"]; ok {
		t.Error("empty supports recorded")
	}
	if versions[1].Licenses != "Apache 2.0" {
		t.Errorf("license kept as published, got %q", versions[1].Licenses)
	}

	odd := versions[2]
	if odd.Artifacts != nil || !odd.PublishedAt.IsZero() || odd.Metadata["url"] != s.srv.URL+"/api/v1/cookbooks/nginx/versions/0.1.1%0A" {
		t.Errorf("unreadable version = %+v", odd)
	}
	if n := s.count("/universe"); n != 0 {
		t.Errorf("FetchVersions read the universe %d times", n)
	}
}

// Version URLs are followed as listed, never rebuilt from the version.
func TestFetchVersionsFollowsListedURLs(t *testing.T) {
	s := newSupermarket(t)
	s.docs["/api/v1/cookbooks/legacy"] = `{"name": "legacy", "versions": ["versions/1_0_0", "/api/v1/cookbooks/legacy/versions/2.0.0-beta.1"]}`
	s.docs["/api/v1/cookbooks/versions/1_0_0"] = `{"version": "1.0.0", "file": "1_0_0/download"}`
	s.docs["/api/v1/cookbooks/legacy/versions/2.0.0-beta.1"] = `{"version": "2.0.0-beta.1"}`

	versions, err := s.registry().FetchVersions(context.Background(), "legacy")
	if err != nil {
		t.Fatalf("FetchVersions: %v", err)
	}
	if len(versions) != 2 || versions[0].Number != "1.0.0" || versions[1].Number != "2.0.0-beta.1" {
		t.Fatalf("versions = %+v", versions)
	}
	if got := versions[0].Artifacts[0].URL; got != s.srv.URL+"/api/v1/cookbooks/versions/1_0_0/download" {
		t.Errorf("relative file URL resolved to %q", got)
	}
	if n := s.count("/api/v1/cookbooks/legacy/versions/1.0.0"); n != 0 {
		t.Error("client rebuilt a version route")
	}
}

func TestFetchVersionsFailsOnServerError(t *testing.T) {
	s := nginxServer(t)
	delete(s.docs, "/api/v1/cookbooks/nginx/versions/12.0.0")
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/cookbooks/nginx/versions/12.0.0" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		s.srv.Config.Handler.ServeHTTP(w, r)
	}))
	defer broken.Close()
	s.docs["/api/v1/cookbooks/nginx"] = strings.ReplaceAll(nginxCookbook, "{{base}}", broken.URL)

	_, err := New(broken.URL, core.NewClient(core.WithMaxRetries(0))).FetchVersions(context.Background(), "nginx")
	var httpErr *core.HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusInternalServerError {
		t.Fatalf("err = %v, want the 500", err)
	}
}

func TestFetchVersionsRefusesForeignURLs(t *testing.T) {
	s := newSupermarket(t)
	s.docs["/api/v1/cookbooks/evil"] = `{"name": "evil", "versions": ["https://attacker.example/api/v1/cookbooks/evil/versions/1.0.0"]}`
	_, err := s.registry().FetchVersions(context.Background(), "evil")
	if err == nil || !strings.Contains(err.Error(), "outside the registry") {
		t.Fatalf("err = %v", err)
	}
}

func TestDeprecatedCookbook(t *testing.T) {
	s := newSupermarket(t)
	s.docs["/api/v1/cookbooks/chef"] = `{
		"name": "chef",
		"maintainer": "chef",
		"deprecated": true,
		"replacement": "{{base}}/api/v1/cookbooks/chef-client",
		"versions": ["{{base}}/api/v1/cookbooks/chef/versions/0.99.9"]
	}`
	s.docs["/api/v1/cookbooks/chef/versions/0.99.9"] = `{"version": "0.99.9"}`
	reg := s.registry()

	pkg, err := reg.FetchPackage(context.Background(), "chef")
	if err != nil {
		t.Fatal(err)
	}
	if pkg.Metadata["deprecated"] != true || pkg.Metadata["replacement"] != "chef-client" ||
		pkg.Metadata["replacement_url"] != s.srv.URL+"/api/v1/cookbooks/chef-client" {
		t.Errorf("Metadata = %#v", pkg.Metadata)
	}

	versions, err := reg.FetchVersions(context.Background(), "chef")
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) != 1 || versions[0].Status != core.StatusDeprecated {
		t.Errorf("versions = %+v", versions)
	}
	v, err := reg.FetchVersion(context.Background(), "chef", "0.99.9")
	if err != nil || v.Status != core.StatusDeprecated {
		t.Errorf("FetchVersion = %+v, %v", v, err)
	}
}

func TestFetchVersion(t *testing.T) {
	s := nginxServer(t)
	reg := s.registry()

	v, err := reg.FetchVersion(context.Background(), "nginx", "12.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if v.Number != "12.0.0" || v.Artifacts[0].Size != 20000 {
		t.Errorf("version = %+v", v)
	}
	if n := s.count("/api/v1/cookbooks/nginx/versions/12.3.4"); n != 0 {
		t.Error("FetchVersion read other versions")
	}

	v, err = reg.FetchVersion(context.Background(), "nginx", "0.1.1\n")
	if err != nil || v.Number != "0.1.1\n" {
		t.Errorf("listed but unreadable version = %+v, %v", v, err)
	}

	for _, version := range []string{"9.9.9", "0.1.1"} {
		_, err = reg.FetchVersion(context.Background(), "nginx", version)
		var nf *core.NotFoundError
		if !errors.As(err, &nf) || nf.Version != version {
			t.Errorf("FetchVersion(%q) err = %v", version, err)
		}
	}
}

const universe = `{
	"nginx": {
		"12.3.4": {"location_type": "opscode", "location_path": "{{base}}/api/v1", "download_url": "{{base}}/api/v1/cookbooks/nginx/versions/12.3.4/download", "dependencies": {"ohai": ">= 5.0", "apt": "~> 7.0"}},
		"12.0.0": {"location_type": "opscode", "location_path": "{{base}}/api/v1", "download_url": "{{base}}/api/v1/cookbooks/nginx/versions/12.0.0/download", "dependencies": {}},
		"0.1.1\n": {"dependencies": {"build-essential": ">= 0.0.0"}}
	},
	"apt": {"7.0.0": {"dependencies": {}}}
}`

func TestFetchDependenciesFromUniverse(t *testing.T) {
	s := nginxServer(t)
	s.universe = universe
	reg := s.registry()
	ctx := context.Background()

	deps, err := reg.FetchDependencies(ctx, "nginx", "12.3.4")
	if err != nil {
		t.Fatal(err)
	}
	want := []core.Dependency{
		{Name: "apt", Requirements: "~> 7.0", Scope: core.Runtime},
		{Name: "ohai", Requirements: ">= 5.0", Scope: core.Runtime},
	}
	if !reflect.DeepEqual(deps, want) {
		t.Errorf("deps = %+v", deps)
	}

	if deps, err := reg.FetchDependencies(ctx, "nginx", "12.0.0"); err != nil || len(deps) != 0 {
		t.Errorf("12.0.0 deps = %+v, %v", deps, err)
	}
	if deps, err := reg.FetchDependencies(ctx, "nginx", "0.1.1\n"); err != nil || len(deps) != 1 || deps[0].Name != "build-essential" {
		t.Errorf("0.1.1\\n deps = %+v, %v", deps, err)
	}
	if _, err := reg.FetchDependencies(ctx, "apt", "7.0.0"); err != nil {
		t.Error(err)
	}

	if n := s.count("/universe"); n != 1 {
		t.Errorf("universe read %d times, want once", n)
	}
	if n := s.count("/api/v1/cookbooks/nginx"); n != 0 {
		t.Errorf("cookbook endpoint read %d times for cached dependencies", n)
	}
}

// A version published after the universe was read comes from its version
// document. The cookbook's own documents keep their fresher data.
func TestFetchDependenciesAfterUniverse(t *testing.T) {
	s := nginxServer(t)
	s.universe = `{"nginx": {"12.0.0": {"dependencies": {}}}}`
	reg := s.registry()
	ctx := context.Background()

	if _, err := reg.FetchDependencies(ctx, "nginx", "12.0.0"); err != nil {
		t.Fatal(err)
	}
	deps, err := reg.FetchDependencies(ctx, "nginx", "12.3.4")
	if err != nil {
		t.Fatal(err)
	}
	// The cookbook's dependency on itself is left out, as in the universe.
	if len(deps) != 2 || deps[0].Name != "apt" || deps[1].Name != "ohai" {
		t.Errorf("deps = %+v", deps)
	}
	if n := s.count("/universe"); n != 1 {
		t.Errorf("universe read %d times, want once", n)
	}

	versions, err := reg.FetchVersions(ctx, "nginx")
	if err != nil || len(versions) != 3 {
		t.Errorf("FetchVersions after the universe = %d versions, %v", len(versions), err)
	}
}

func TestFetchDependenciesNotFound(t *testing.T) {
	s := nginxServer(t)
	s.universe = universe
	reg := s.registry()

	_, err := reg.FetchDependencies(context.Background(), "missing", "1.0.0")
	if !errors.Is(err, core.ErrNotFound) {
		t.Errorf("missing cookbook err = %v", err)
	}
	_, err = reg.FetchDependencies(context.Background(), "nginx", "9.9.9")
	var nf *core.NotFoundError
	if !errors.As(err, &nf) || nf.Version != "9.9.9" {
		t.Errorf("missing version err = %v", err)
	}
}

func TestUniverseTooLarge(t *testing.T) {
	s := nginxServer(t)
	s.universe = universe
	reg := New(s.srv.URL, core.NewClient(core.WithMaxRetries(0), client.WithMaxStreamSize(64)))

	_, err := reg.FetchDependencies(context.Background(), "nginx", "12.3.4")
	if !errors.Is(err, client.ErrResponseTooLarge) {
		t.Fatalf("err = %v, want ErrResponseTooLarge", err)
	}
}

// A truncated universe is an error and isn't cached, so a later call reads
// it again.
func TestUniverseTruncated(t *testing.T) {
	s := nginxServer(t)
	s.universe = universe[:len(universe)/2]
	reg := s.registry()

	if _, err := reg.FetchDependencies(context.Background(), "nginx", "12.3.4"); err == nil {
		t.Fatal("truncated universe accepted")
	}
	s.mu.Lock()
	s.universe = universe
	s.mu.Unlock()
	deps, err := reg.FetchDependencies(context.Background(), "nginx", "12.3.4")
	if err != nil || len(deps) != 2 {
		t.Fatalf("deps = %+v, %v", deps, err)
	}
	if n := s.count("/universe"); n != 2 {
		t.Errorf("universe read %d times, want twice", n)
	}
}

type authTransport struct{ token string }

func (a authTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+a.token)
	return http.DefaultTransport.RoundTrip(req)
}

// A private server under a path prefix, which redirects, gets the caller's
// authentication on every request.
func TestCustomServerAuthAndRedirects(t *testing.T) {
	var mu sync.Mutex
	var unauthenticated []string
	mux := http.NewServeMux()
	var srv *httptest.Server
	mux.HandleFunc("/supermarket/api/v1/cookbooks/Internal", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/supermarket/api/v1/cookbooks/internal", http.StatusMovedPermanently)
	})
	mux.HandleFunc("/supermarket/api/v1/cookbooks/internal", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"name":     "internal",
			"versions": []string{srv.URL + "/supermarket/api/v1/cookbooks/internal/versions/1.2.3"},
		})
	})
	mux.HandleFunc("/supermarket/api/v1/cookbooks/internal/versions/1.2.3", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"version": "1.2.3", "dependencies": {"base": "= 2.0.0", "internal": ">= 0.0.0"}}`))
	})
	mux.HandleFunc("/supermarket/universe", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	})
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			mu.Lock()
			unauthenticated = append(unauthenticated, r.URL.Path)
			mu.Unlock()
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	defer srv.Close()

	c := core.NewClient(core.WithMaxRetries(0), client.WithTransport(authTransport{token: "secret"}))
	reg := New(srv.URL+"/supermarket/", c)
	ctx := context.Background()

	versions, err := reg.FetchVersions(ctx, "Internal")
	if err != nil || len(versions) != 1 || versions[0].Number != "1.2.3" {
		t.Fatalf("FetchVersions = %+v, %v", versions, err)
	}
	// The lookup redirects to the cookbook's own spelling, whose dependency
	// on itself is left out.
	deps, err := reg.FetchDependencies(ctx, "Internal", "1.2.3")
	if err != nil || len(deps) != 1 || deps[0].Requirements != "= 2.0.0" {
		t.Fatalf("FetchDependencies = %+v, %v", deps, err)
	}
	if len(unauthenticated) != 0 {
		t.Errorf("requests without authentication: %v", unauthenticated)
	}
	if got := reg.URLs().Registry("internal", ""); got != srv.URL+"/supermarket/cookbooks/internal" {
		t.Errorf("Registry URL = %q", got)
	}
}

func TestMissingOptionalFields(t *testing.T) {
	s := newSupermarket(t)
	s.docs["/api/v1/cookbooks/bare"] = `{"name": "bare", "maintainer": null, "category": null, "latest_version": null, "issues_url": null, "metrics": null, "versions": ["{{base}}/api/v1/cookbooks/bare/versions/1.0.0"]}`
	s.docs["/api/v1/cookbooks/bare/versions/1.0.0"] = `{"version": "1.0.0", "license": null, "tarball_file_size": null, "published_at": null, "file": null, "supports": null, "dependencies": null}`
	reg := s.registry()
	ctx := context.Background()

	pkg, err := reg.FetchPackage(ctx, "bare")
	if err != nil {
		t.Fatal(err)
	}
	if pkg.LatestVersion != "" || pkg.Maintainers != nil || !reflect.DeepEqual(pkg.Metadata, map[string]any{"deprecated": false}) {
		t.Errorf("package = %+v", pkg)
	}
	versions, err := reg.FetchVersions(ctx, "bare")
	if err != nil || len(versions) != 1 {
		t.Fatalf("versions = %+v, %v", versions, err)
	}
	if v := versions[0]; v.Artifacts != nil || !v.PublishedAt.IsZero() || v.Licenses != "" {
		t.Errorf("version = %+v", v)
	}
	maintainers, err := reg.FetchMaintainers(ctx, "bare")
	if err != nil || maintainers != nil {
		t.Errorf("maintainers = %+v, %v", maintainers, err)
	}
	s.universe = `{}`
	deps, err := reg.FetchDependencies(ctx, "bare", "1.0.0")
	if err != nil || len(deps) != 0 {
		t.Errorf("deps = %+v, %v", deps, err)
	}
}

func TestNotFound(t *testing.T) {
	s := newSupermarket(t)
	reg := s.registry()
	ctx := context.Background()

	if _, err := reg.FetchPackage(ctx, "missing"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("FetchPackage err = %v", err)
	}
	if _, err := reg.FetchVersions(ctx, "missing"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("FetchVersions err = %v", err)
	}
	if _, err := reg.FetchMaintainers(ctx, "missing"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("FetchMaintainers err = %v", err)
	}
	if _, err := reg.FetchVersion(ctx, "missing", "1.0.0"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("FetchVersion err = %v", err)
	}
}

func TestFetchMaintainers(t *testing.T) {
	s := nginxServer(t)
	maintainers, err := s.registry().FetchMaintainers(context.Background(), "nginx")
	if err != nil {
		t.Fatal(err)
	}
	if len(maintainers) != 1 || maintainers[0].Login != "sous-chefs" || maintainers[0].Role != "owner" {
		t.Errorf("maintainers = %+v", maintainers)
	}
}

func TestURLs(t *testing.T) {
	reg := New("", nil)
	if reg.Ecosystem() != "chef" {
		t.Errorf("Ecosystem = %q", reg.Ecosystem())
	}
	u := reg.URLs()
	tests := []struct{ got, want string }{
		{u.Registry("nginx", ""), "https://supermarket.chef.io/cookbooks/nginx"},
		{u.Registry("nginx", "12.3.4"), "https://supermarket.chef.io/cookbooks/nginx/versions/12.3.4"},
		{u.Documentation("nginx", "12.3.4"), "https://supermarket.chef.io/cookbooks/nginx/versions/12.3.4"},
		{u.Download("nginx", "12.3.4"), "https://supermarket.chef.io/api/v1/cookbooks/nginx/versions/12.3.4/download"},
		{u.Download("nginx", ""), ""},
		{u.PURL("nginx", "12.3.4"), ""},
	}
	for _, tt := range tests {
		if tt.got != tt.want {
			t.Errorf("got %q, want %q", tt.got, tt.want)
		}
	}
}

func TestRelativeRegistryURL(t *testing.T) {
	_, err := New("supermarket.example", nil).FetchPackage(context.Background(), "nginx")
	if err == nil || !strings.Contains(err.Error(), "not absolute") {
		t.Errorf("err = %v", err)
	}
}

// A listed URL that names a version another way, as Supermarket reads
// 1_0_0 as 1.0.0, is matched through the version its document publishes.
func TestFetchVersionThroughAnotherIdentifier(t *testing.T) {
	s := newSupermarket(t)
	s.docs["/api/v1/cookbooks/legacy"] = `{"name": "legacy", "versions": ["{{base}}/api/v1/cookbooks/legacy/versions/2_0_0", "{{base}}/api/v1/cookbooks/legacy/versions/1_0_0"]}`
	s.docs["/api/v1/cookbooks/legacy/versions/2_0_0"] = `{"version": "2.0.0"}`
	s.docs["/api/v1/cookbooks/legacy/versions/1_0_0"] = `{"version": "1.0.0", "dependencies": {"apt": ">= 1.0"}}`
	s.universe = `{}`
	reg := s.registry()
	ctx := context.Background()

	v, err := reg.FetchVersion(ctx, "legacy", "1.0.0")
	if err != nil || v.Number != "1.0.0" {
		t.Fatalf("FetchVersion = %+v, %v", v, err)
	}
	if n := s.count("/api/v1/cookbooks/legacy/versions/2_0_0"); n != 0 {
		t.Errorf("read a version whose URL can't name 1.0.0 %d times", n)
	}
	deps, err := reg.FetchDependencies(ctx, "legacy", "1.0.0")
	if err != nil || len(deps) != 1 || deps[0].Name != "apt" {
		t.Errorf("FetchDependencies = %+v, %v", deps, err)
	}

	// The exact string still has to match: 1_0_0 is published as 1.0.0.
	if _, err := reg.FetchVersion(ctx, "legacy", "1_0_0"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("FetchVersion(1_0_0) err = %v", err)
	}
	if _, err := reg.FetchVersion(ctx, "legacy", "3.0.0"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("FetchVersion(3.0.0) err = %v", err)
	}
}

// A version URL on the registry may redirect within it, but not elsewhere,
// since the caller's transport would authenticate the redirected request.
func TestVersionRedirects(t *testing.T) {
	var foreignHits int
	var mu sync.Mutex
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		foreignHits++
		mu.Unlock()
		_, _ = w.Write([]byte(`{"version": "2.0.0"}`))
	}))
	defer foreign.Close()

	s := newSupermarket(t)
	s.docs["/api/v1/cookbooks/moved"] = `{"name": "moved", "versions": ["{{base}}/api/v1/cookbooks/moved/versions/1.0.0"]}`
	s.docs["/api/v1/cookbooks/moved/versions/1.0.0/real"] = `{"version": "1.0.0", "file": "download"}`
	s.docs["/api/v1/cookbooks/leaky"] = `{"name": "leaky", "versions": ["{{base}}/api/v1/cookbooks/leaky/versions/2.0.0"]}`
	inner := s.srv.Config.Handler
	s.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/cookbooks/moved/versions/1.0.0":
			http.Redirect(w, r, "/api/v1/cookbooks/moved/versions/1.0.0/real", http.StatusFound)
		case "/api/v1/cookbooks/leaky/versions/2.0.0":
			http.Redirect(w, r, foreign.URL+"/steal", http.StatusFound)
		default:
			inner.ServeHTTP(w, r)
		}
	})
	c := core.NewClient(core.WithMaxRetries(0), client.WithTransport(authTransport{token: "secret"}))
	reg := New(s.srv.URL, c)
	ctx := context.Background()

	v, err := reg.FetchVersion(ctx, "moved", "1.0.0")
	if err != nil || v.Number != "1.0.0" {
		t.Fatalf("same-origin redirect: %+v, %v", v, err)
	}
	// A relative file resolves against the document the redirect served.
	if got := v.Artifacts[0].URL; got != s.srv.URL+"/api/v1/cookbooks/moved/versions/1.0.0/download" {
		t.Errorf("file after redirect resolved to %q", got)
	}
	_, err = reg.FetchVersions(ctx, "leaky")
	if err == nil || !strings.Contains(err.Error(), "outside the registry") {
		t.Errorf("foreign redirect err = %v", err)
	}
	if foreignHits != 0 {
		t.Errorf("foreign server received %d requests", foreignHits)
	}

	// A redirect policy of the caller's own still applies.
	strict := &http.Client{
		Transport: authTransport{token: "secret"},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("no redirects")
		},
	}
	reg = New(s.srv.URL, core.NewClient(core.WithMaxRetries(0), client.WithHTTPClient(strict)))
	if _, err := reg.FetchVersion(ctx, "moved", "1.0.0"); err == nil || !strings.Contains(err.Error(), "no redirects") {
		t.Errorf("caller policy err = %v", err)
	}
}

// blockingUniverse serves the universe once release is closed.
func blockingUniverse(t *testing.T) (*supermarket, chan struct{}, chan struct{}) {
	t.Helper()
	s := nginxServer(t)
	s.universe = universe
	started := make(chan struct{}, 8)
	release := make(chan struct{})
	inner := s.srv.Config.Handler
	s.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/universe" {
			started <- struct{}{}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		inner.ServeHTTP(w, r)
	})
	return s, started, release
}

// A call waiting on another's universe download returns when its own
// context ends. The download still completes for the call that started it.
func TestUniverseWaiterHonoursContext(t *testing.T) {
	s, started, release := blockingUniverse(t)
	reg := s.registry()

	leader := make(chan error, 1)
	go func() {
		_, err := reg.FetchDependencies(context.Background(), "nginx", "12.3.4")
		leader <- err
	}()
	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := reg.FetchDependencies(ctx, "nginx", "12.0.0"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiter err = %v", err)
	}

	close(release)
	if err := <-leader; err != nil {
		t.Fatalf("leader err = %v", err)
	}
	if _, err := reg.FetchDependencies(context.Background(), "nginx", "12.0.0"); err != nil {
		t.Fatal(err)
	}
	if n := s.count("/universe"); n != 1 {
		t.Errorf("universe read %d times, want once", n)
	}
}

// When the call downloading the universe gives up, a waiter whose context
// is still live downloads it itself.
func TestUniverseWaiterRetriesAbandonedDownload(t *testing.T) {
	s, started, release := blockingUniverse(t)
	reg := s.registry()

	ctx, cancel := context.WithCancel(context.Background())
	leader := make(chan error, 1)
	go func() {
		_, err := reg.FetchDependencies(ctx, "nginx", "12.3.4")
		leader <- err
	}()
	<-started

	waiter := make(chan error, 1)
	go func() {
		_, err := reg.FetchDependencies(context.Background(), "nginx", "12.0.0")
		waiter <- err
	}()
	cancel()
	if err := <-leader; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader err = %v", err)
	}
	select {
	case <-started:
	case err := <-waiter:
		t.Fatalf("waiter returned %v without downloading the universe", err)
	case <-time.After(5 * time.Second):
		t.Fatal("waiter did not download the universe")
	}
	close(release)
	if err := <-waiter; err != nil {
		t.Fatalf("waiter err = %v", err)
	}
}

// gatedTransport holds each /universe request until release is closed, then
// answers it with finish.
type gatedTransport struct {
	started chan struct{}
	release chan struct{}
	finish  func(*http.Request) (*http.Response, error)
}

func (g gatedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path != "/universe" {
		return http.DefaultTransport.RoundTrip(req)
	}
	g.started <- struct{}{}
	<-g.release
	return g.finish(req)
}

// sharedUniverseFailure starts a download that fails with finish once a
// second call is waiting on it, then returns both calls' errors.
func sharedUniverseFailure(t *testing.T, timeout time.Duration, leaderCtx context.Context,
	finish func(*http.Request) (*http.Response, error),
) (requests int, leaderErr, waiterErr error) {
	t.Helper()
	s := nginxServer(t)
	gate := gatedTransport{started: make(chan struct{}, 8), release: make(chan struct{}), finish: finish}
	hc := &http.Client{Timeout: timeout, Transport: gate}
	reg := New(s.srv.URL, core.NewClient(core.WithMaxRetries(0), client.WithHTTPClient(hc)))
	attached := make(chan struct{}, 1)
	reg.onWait = func() { attached <- struct{}{} }

	leader := make(chan error, 1)
	go func() {
		_, err := reg.FetchDependencies(leaderCtx, "nginx", "12.3.4")
		leader <- err
	}()
	<-gate.started

	waiter := make(chan error, 1)
	go func() {
		_, err := reg.FetchDependencies(context.Background(), "nginx", "12.0.0")
		waiter <- err
	}()
	<-attached
	close(gate.release)

	leaderErr, waiterErr = <-leader, <-waiter
	return 1 + len(gate.started), leaderErr, waiterErr
}

// A client timeout on the universe download is the download's own failure,
// so a waiting call returns it rather than starting another download.
func TestUniverseClientTimeoutIsShared(t *testing.T) {
	leaderCtx := context.Background()
	requests, leaderErr, waiterErr := sharedUniverseFailure(t, 20*time.Millisecond, leaderCtx,
		func(req *http.Request) (*http.Response, error) {
			<-req.Context().Done()
			return nil, req.Context().Err()
		})
	if !errors.Is(leaderErr, context.DeadlineExceeded) || leaderCtx.Err() != nil {
		t.Fatalf("leader err = %v, leader context err = %v", leaderErr, leaderCtx.Err())
	}
	if waiterErr != leaderErr { //nolint:errorlint // the waiter must get the download's own error
		t.Errorf("waiter err = %v, want %v", waiterErr, leaderErr)
	}
	if requests != 1 {
		t.Errorf("universe requested %d times, want once", requests)
	}
}

// A download that failed on its own is not retried by a waiter, even when
// the downloading caller's context ends before the failure is recorded.
func TestUniverseServerErrorIsSharedAfterLeaderCancel(t *testing.T) {
	leaderCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	requests, leaderErr, waiterErr := sharedUniverseFailure(t, 0, leaderCtx,
		func(req *http.Request) (*http.Response, error) {
			cancel()
			return &http.Response{
				StatusCode: http.StatusInternalServerError,
				Body:       http.NoBody,
				Request:    req,
			}, nil
		})
	if leaderErr == nil || errors.Is(leaderErr, context.Canceled) {
		t.Fatalf("leader err = %v", leaderErr)
	}
	if waiterErr != leaderErr { //nolint:errorlint // the waiter must get the download's own error
		t.Errorf("waiter err = %v, want %v", waiterErr, leaderErr)
	}
	if requests != 1 {
		t.Errorf("universe requested %d times, want once", requests)
	}
}

// expiringContext is a context whose deadline the test ends by hand.
type expiringContext struct {
	context.Context
	done   chan struct{}
	expire func()
}

func newExpiringContext() *expiringContext {
	c := &expiringContext{Context: context.Background(), done: make(chan struct{})}
	c.expire = sync.OnceFunc(func() { close(c.done) })
	return c
}

func (c *expiringContext) Done() <-chan struct{} { return c.done }

func (c *expiringContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// A client timeout stays the download's own failure when the downloading
// caller's deadline passes before it is recorded.
func TestUniverseClientTimeoutIsSharedAfterLeaderDeadline(t *testing.T) {
	leaderCtx := newExpiringContext()
	requests, leaderErr, waiterErr := sharedUniverseFailure(t, 20*time.Millisecond, leaderCtx,
		func(req *http.Request) (*http.Response, error) {
			<-req.Context().Done()
			err := req.Context().Err()
			leaderCtx.expire()
			return nil, err
		})
	if !errors.Is(leaderErr, context.DeadlineExceeded) || leaderCtx.Err() == nil {
		t.Fatalf("leader err = %v, leader context err = %v", leaderErr, leaderCtx.Err())
	}
	if waiterErr != leaderErr { //nolint:errorlint // the waiter must get the download's own error
		t.Errorf("waiter err = %v, want %v", waiterErr, leaderErr)
	}
	if requests != 1 {
		t.Errorf("universe requested %d times, want once", requests)
	}
}

// An empty version names no listed version, even one whose URL names none.
func TestFetchVersionEmpty(t *testing.T) {
	s := newSupermarket(t)
	s.docs["/api/v1/cookbooks/odd"] = `{"name": "odd", "versions": ["/api/v1/cookbooks/odd/latest"]}`
	_, err := s.registry().FetchVersion(context.Background(), "odd", "")
	var nf *core.NotFoundError
	if !errors.As(err, &nf) {
		t.Fatalf("err = %v, want NotFoundError", err)
	}
}
