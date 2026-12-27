package clojars

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/git-pkgs/registries/internal/core"
)

// newFixtureServer stands in for clojars.org and, under /repo, repo.clojars.org.
func newFixtureServer(t *testing.T) *httptest.Server {
	t.Helper()
	files := map[string]string{
		"/api/artifacts/cheshire/cheshire":                   "artifact.cheshire.json",
		"/api/artifacts/hiccup/hiccup":                       "artifact.hiccup.json",
		"/repo/cheshire/cheshire/6.2.1/cheshire-6.2.1.pom":   "cheshire-6.2.1.pom",
		"/repo/cheshire/cheshire/5.13.0/cheshire-5.13.0.pom": "cheshire-5.13.0.pom",
		"/repo/hiccup/hiccup/2.0.0/hiccup-2.0.0.pom":         "hiccup-2.0.0.pom",
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		file, ok := files[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		data, err := os.ReadFile(filepath.Join("testdata", file))
		if err != nil {
			t.Error(err)
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestParseCoordinates(t *testing.T) {
	tests := []struct {
		input    string
		group    string
		artifact string
	}{
		{"ring/ring-core", "ring", "ring-core"},
		{"compojure", "compojure", "compojure"},
		{"org.clojure/clojure", "org.clojure", "clojure"},
	}

	for _, tt := range tests {
		g, a := ParseCoordinates(tt.input)
		if g != tt.group || a != tt.artifact {
			t.Errorf("ParseCoordinates(%q) = (%q, %q), want (%q, %q)",
				tt.input, g, a, tt.group, tt.artifact)
		}
	}
}

func TestFetchPackage(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	pkg, err := reg.FetchPackage(context.Background(), "cheshire/cheshire")
	if err != nil {
		t.Fatalf("FetchPackage failed: %v", err)
	}
	if pkg.Name != "cheshire" || pkg.Description != "JSON and JSON SMILE encoding, fast." || pkg.Namespace != "cheshire" {
		t.Errorf("FetchPackage = %+v", pkg)
	}
	// The scm and the license are on the artifact, as they are for hiccup
	if pkg.Repository != "https://github.com/dakrone/cheshire" || pkg.Licenses != "The MIT License" {
		t.Errorf("Repository = %q, Licenses = %q", pkg.Repository, pkg.Licenses)
	}
	if pkg.Homepage != "https://github.com/dakrone/cheshire" || pkg.LatestVersion != "6.2.1" {
		t.Errorf("Homepage = %q, LatestVersion = %q", pkg.Homepage, pkg.LatestVersion)
	}

	pkg, err = reg.FetchPackage(context.Background(), "hiccup")
	if err != nil || pkg.Name != "hiccup" || pkg.Repository != "https://github.com/weavejester/hiccup" || pkg.Licenses != "Eclipse Public License" || pkg.LatestVersion != "2.0.0" {
		t.Errorf("FetchPackage(hiccup) = %+v, %v", pkg, err)
	}
}

func TestRepositoryOfScm(t *testing.T) {
	tests := []struct {
		scm  scmInfo
		want string
	}{
		{scmInfo{URL: "https://github.com/a/b"}, "https://github.com/a/b"},
		{scmInfo{URL: "https://github.com/a/b.git"}, "https://github.com/a/b"},
		{scmInfo{URL: "git@github.com:a/b.git"}, "https://github.com/a/b"},
		{scmInfo{URL: "http://github.com/a/b/tree/master/sub"}, "https://github.com/a/b"},
		{scmInfo{URL: "https://example.com/FIXME", Connection: "scm:git:git://github.com/a/b.git"}, "https://github.com/a/b"},
		{scmInfo{URL: "https://example.com/FIXME"}, ""},
		{scmInfo{URL: "https://github.com/a/b", Connection: "scm:git:git://github.com/x/y.git"}, "https://github.com/a/b"},
		{scmInfo{Connection: "scm:git:git://github.com/a/b.git"}, "https://github.com/a/b"},
		{scmInfo{Connection: "git://github.com/a/b.git"}, ""},
		{scmInfo{Connection: "other:git:git://github.com/a/b.git"}, ""},
		{scmInfo{Connection: "scm:svn"}, ""},
		{scmInfo{}, ""},
	}
	for _, tt := range tests {
		if got := tt.scm.repository(); got != tt.want {
			t.Errorf("%+v.repository() = %q, want %q", tt.scm, got, tt.want)
		}
	}
}

func TestFetchPackageLicenseWithoutName(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"group_name":"g","jar_name":"a","licenses":[{"name":"EPL"},{"url":"http://example.com/license"},{}]}`))
	}))
	defer server.Close()

	pkg, err := New(server.URL, core.DefaultClient()).FetchPackage(context.Background(), "g/a")
	if err != nil || pkg.Licenses != "EPL,http://example.com/license" || pkg.Name != "g/a" {
		t.Errorf("FetchPackage = %+v, %v", pkg, err)
	}
}

func TestFetchVersions(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	versions, err := reg.FetchVersions(context.Background(), "cheshire")
	if err != nil {
		t.Fatalf("FetchVersions failed: %v", err)
	}
	if len(versions) != 59 || versions[0].Number != "6.2.1" || versions[1].Number != "6.2.0" {
		t.Fatalf("got %d versions starting %v", len(versions), versions[0].Number)
	}
	if versions[0].Metadata["downloads"] != 118776 {
		t.Errorf("downloads = %v", versions[0].Metadata["downloads"])
	}
}

func TestFetchVersionsMakesOneRequest(t *testing.T) {
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		_, _ = w.Write([]byte(`{"group_name":"g","jar_name":"a","recent_versions":[{"version":"1"},{"version":"2"},{"version":"3"}]}`))
	}))
	defer server.Close()

	versions, err := New(server.URL, core.DefaultClient()).FetchVersions(context.Background(), "g/a")
	if err != nil || len(versions) != 3 {
		t.Fatalf("FetchVersions = %v, %v", versions, err)
	}
	// There is no endpoint for a single version, so asking for each of them would only fail
	if !slices.Equal(paths, []string{"/api/artifacts/g/a"}) {
		t.Errorf("requests = %v, want one", paths)
	}
}

func TestFetchDependencies(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	type dep struct {
		req   string
		scope core.Scope
	}
	collect := func(name, version string) map[string]dep {
		deps, err := reg.FetchDependencies(context.Background(), name, version)
		if err != nil {
			t.Fatalf("FetchDependencies(%s %s) failed: %v", name, version, err)
		}
		got := map[string]dep{}
		for _, d := range deps {
			got[d.Name] = dep{d.Requirements, d.Scope}
		}
		return got
	}

	// Every release has its own declarations. The exclusions inside the
	// dependencies are not dependencies themselves.
	latest := collect("cheshire/cheshire", "6.2.1")
	want := map[string]dep{
		"com.fasterxml.jackson.core/jackson-core":                   {"2.21.8", core.Runtime},
		"com.fasterxml.jackson.dataformat/jackson-dataformat-smile": {"2.21.8", core.Runtime},
		"com.fasterxml.jackson.dataformat/jackson-dataformat-cbor":  {"2.21.8", core.Runtime},
		"tigris":                      {"0.1.2", core.Runtime},
		"org.clojure/clojure":         {"1.12.2", core.Test},
		"org.clojure/test.generative": {"0.1.4", core.Test},
		"org.clojure/tools.namespace": {"0.3.1", core.Test},
	}
	if len(latest) != len(want) {
		t.Errorf("6.2.1 has %d dependencies %v, want %d", len(latest), latest, len(want))
	}
	for name, w := range want {
		if latest[name] != w {
			t.Errorf("6.2.1 %s = %+v, want %+v", name, latest[name], w)
		}
	}

	older := collect("cheshire", "5.13.0")
	if older["com.fasterxml.jackson.core/jackson-core"].req != "2.17.0" || older["org.clojure/clojure"].req != "1.11.2" {
		t.Errorf("5.13.0 = %v, want its own versions", older)
	}

	// An empty dependencyManagement is not a dependency
	hiccup := collect("hiccup", "2.0.0")
	if len(hiccup) != 2 || hiccup["org.clojure/clojure"].req != "1.7.0" || hiccup["criterium"].scope != core.Test {
		t.Errorf("hiccup 2.0.0 = %v", hiccup)
	}
}

func TestFetchDependenciesNotFound(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	var notFound *core.NotFoundError
	_, err := reg.FetchDependencies(context.Background(), "cheshire", "9.9.9")
	if !errors.As(err, &notFound) || notFound.Version != "9.9.9" {
		t.Errorf("err = %v, want NotFoundError for the version", err)
	}
	if _, err := reg.FetchPackage(context.Background(), "nonexistent"); !errors.As(err, &notFound) || notFound.Version != "" {
		t.Errorf("FetchPackage err = %v, want NotFoundError for the package", err)
	}
	if _, err := reg.FetchVersions(context.Background(), "nonexistent"); !errors.As(err, &notFound) {
		t.Errorf("FetchVersions err = %v, want NotFoundError", err)
	}
}

func TestFetchDependenciesReadsOptionalAndOnlyProjectDependencies(t *testing.T) {
	files := map[string]string{
		"/repo/p/q/1/q-1.pom": `<?xml version="1.0"?>
<project xmlns="https://maven.apache.org/POM/4.0.0">
  <parent><groupId>p</groupId><artifactId>parent</artifactId><version>1</version></parent>
  <artifactId>q</artifactId>
  <properties><same.version>3.1</same.version></properties>
  <dependencyManagement><dependencies>
    <dependency><groupId>managed</groupId><artifactId>managed</artifactId><version>9</version></dependency>
  </dependencies></dependencyManagement>
  <dependencies>
    <dependency><groupId>g</groupId><artifactId>a</artifactId><version>1.0</version><optional>true</optional></dependency>
    <dependency><groupId>same</groupId><artifactId>same</artifactId><version>${same.version}</version><scope>provided</scope><optional>false</optional></dependency>
    <dependency><groupId>x</groupId><artifactId>y</artifactId></dependency>
  </dependencies>
  <build><plugins><plugin><dependencies>
    <dependency><groupId>plugin</groupId><artifactId>plugin</artifactId><version>1</version></dependency>
  </dependencies></plugin></plugins></build>
</project>`,
		"/repo/p/parent/1/parent-1.pom": `<?xml version="1.0"?>
<project xmlns="https://maven.apache.org/POM/4.0.0">
  <groupId>p</groupId><artifactId>parent</artifactId><version>1</version>
  <dependencyManagement><dependencies>
    <dependency><groupId>x</groupId><artifactId>y</artifactId><version>7.0</version></dependency>
  </dependencies></dependencyManagement>
</project>`,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()

	deps, err := New(server.URL, core.DefaultClient()).FetchDependencies(context.Background(), "p/q", "1")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range deps {
		got = append(got, strings.Join([]string{d.Name, d.Requirements, string(d.Scope), map[bool]string{true: "optional", false: "required"}[d.Optional]}, "|"))
	}
	want := []string{"g/a|1.0|optional|optional", "same|3.1|build|required", "x/y|7.0|runtime|required"}
	if !slices.Equal(got, want) {
		t.Errorf("dependencies = %q, want %q", got, want)
	}
}

func TestFetchDependenciesRejectsAnUnreadablePOM(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<project><dependencies><dependency>"))
	}))
	defer server.Close()

	_, err := New(server.URL, core.DefaultClient()).FetchDependencies(context.Background(), "p", "1")
	var notFound *core.NotFoundError
	if err == nil || errors.As(err, &notFound) {
		t.Errorf("err = %v, want a failure to read the POM", err)
	}
}

func TestRepoURL(t *testing.T) {
	if got := New("", nil).repoURL; got != "https://repo.clojars.org" {
		t.Errorf("repoURL = %s", got)
	}
	if got := New("https://mirror.example.com/", nil).repoURL; got != "https://mirror.example.com/repo" {
		t.Errorf("repoURL on a mirror = %s", got)
	}
}

func TestURLBuilder(t *testing.T) {
	reg := New("https://clojars.org", nil)
	urls := reg.URLs()

	tests := []struct {
		name     string
		fn       func() string
		expected string
	}{
		{"registry_grouped", func() string { return urls.Registry("ring/ring-core", "1.11.0") }, "https://clojars.org/ring/ring-core/versions/1.11.0"},
		{"registry_single", func() string { return urls.Registry("compojure", "1.7.0") }, "https://clojars.org/compojure/versions/1.7.0"},
		{"download", func() string { return urls.Download("ring/ring-core", "1.11.0") }, "https://repo.clojars.org/ring/ring-core/1.11.0/ring-core-1.11.0.jar"},
		{"documentation", func() string { return urls.Documentation("ring/ring-core", "") }, "https://cljdoc.org/d/ring/ring-core/CURRENT"},
		{"purl", func() string { return urls.PURL("ring/ring-core", "1.11.0") }, "pkg:clojars/ring/ring-core@1.11.0"},
		{"purl_single", func() string { return urls.PURL("compojure", "1.7.0") }, "pkg:clojars/compojure/compojure@1.7.0"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.fn()
			if got != tt.expected {
				t.Errorf("expected %q, got %q", tt.expected, got)
			}
		})
	}
}

func TestEcosystem(t *testing.T) {
	reg := New("", nil)
	if reg.Ecosystem() != "clojars" {
		t.Errorf("expected ecosystem 'clojars', got %q", reg.Ecosystem())
	}
}
