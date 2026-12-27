package cpan

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"github.com/git-pkgs/registries/internal/core"
)

// newFixtureServer stands in for fastapi.metacpan.org; the files in testdata are recorded responses.
func newFixtureServer(t *testing.T) *httptest.Server {
	t.Helper()
	search := regexp.MustCompile(`^distribution:"(.*)" AND version:"(.*)"$`)
	serve := func(w http.ResponseWriter, file string) {
		data, err := os.ReadFile(filepath.Join("testdata", file))
		if err != nil {
			t.Errorf("reading %s: %v", file, err)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write(data)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/release/Moose", "/v1/release/JSON-MaybeXS", "/v1/release/libwww-perl":
			serve(w, "release."+filepath.Base(r.URL.Path)+".json")
		case "/v1/module/LWP::UserAgent":
			serve(w, "module.LWP-UserAgent.json")
		case "/v1/author/ETHER":
			serve(w, "author.ETHER.json")
		case "/v1/release/_search":
			m := search.FindStringSubmatch(r.URL.Query().Get("q"))
			if m == nil {
				t.Errorf("unexpected query %q", r.URL.Query().Get("q"))
				return
			}
			file := "search." + m[1] + "-" + m[2] + ".json"
			if _, err := os.Stat(filepath.Join("testdata", file)); err != nil {
				_, _ = w.Write([]byte(`{"hits":{"total":0,"hits":[]}}`))
				return
			}
			serve(w, file)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not found","code":404}`))
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func TestFetchPackage(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	pkg, err := reg.FetchPackage(context.Background(), "Moose")
	if err != nil {
		t.Fatalf("FetchPackage failed: %v", err)
	}
	// The module endpoint describes the file Moose.pm. The package is the distribution.
	if pkg.Name != "Moose" {
		t.Errorf("Name = %q, want Moose", pkg.Name)
	}
	if pkg.Description != "A postmodern object system for Perl 5" || pkg.Licenses != "perl_5" || pkg.LatestVersion != "2.4001" {
		t.Errorf("FetchPackage = %+v", pkg)
	}
	if pkg.Repository != "https://github.com/moose/Moose" || pkg.Homepage != "http://moose.perl.org/" {
		t.Errorf("Repository = %q, Homepage = %q", pkg.Repository, pkg.Homepage)
	}
	if pkg.Metadata["author"] != "ETHER" || pkg.Metadata["bugtracker"] != "https://rt.cpan.org/Dist/Display.html?Name=Moose" {
		t.Errorf("Metadata = %v", pkg.Metadata)
	}

	pkg, err = reg.FetchPackage(context.Background(), "JSON-MaybeXS")
	if err != nil || pkg.Name != "JSON-MaybeXS" || pkg.Description == "" || pkg.LatestVersion != "1.004008" {
		t.Errorf("FetchPackage(JSON-MaybeXS) = %+v, %v", pkg, err)
	}
}

func TestFetchPackageResolvesAModuleToItsDistribution(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	// LWP::UserAgent is a module of the distribution libwww-perl
	pkg, err := reg.FetchPackage(context.Background(), "LWP::UserAgent")
	if err != nil {
		t.Fatalf("FetchPackage failed: %v", err)
	}
	if pkg.Name != "libwww-perl" || pkg.LatestVersion != "6.83" || pkg.Description != "The World-Wide Web library for Perl" {
		t.Errorf("FetchPackage(LWP::UserAgent) = %+v", pkg)
	}
	maintainers, err := reg.FetchMaintainers(context.Background(), "LWP::UserAgent")
	if err != nil || len(maintainers) != 1 || maintainers[0].Login != "OALDERS" {
		t.Errorf("FetchMaintainers(LWP::UserAgent) = %+v, %v", maintainers, err)
	}

	var notFound *core.NotFoundError
	if _, err := reg.FetchPackage(context.Background(), "No::Such::Module"); !errors.As(err, &notFound) || notFound.Name != "No::Such::Module" {
		t.Errorf("unknown module err = %v, want NotFoundError", err)
	}
}

func TestModuleIsOnlyLookedUpWhenTheDistributionIsMissing(t *testing.T) {
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		_, _ = w.Write([]byte(`{"distribution":"JSON-MaybeXS","version":"1"}`))
	}))
	defer server.Close()

	if _, err := New(server.URL, core.DefaultClient()).FetchPackage(context.Background(), "JSON::MaybeXS"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(paths, []string{"/v1/release/JSON-MaybeXS"}) {
		t.Errorf("requests = %v, want one release request", paths)
	}
}

func TestFetchPackageAcceptsModuleSyntax(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	pkg, err := reg.FetchPackage(context.Background(), "JSON::MaybeXS")
	if err != nil || pkg.Name != "JSON-MaybeXS" {
		t.Errorf("FetchPackage(JSON::MaybeXS) = %+v, %v", pkg, err)
	}
}

func TestFetchVersions(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := releaseSearchResponse{
			Hits: struct {
				Hits []struct {
					Source releaseInfo `json:"_source"`
				} `json:"hits"`
			}{
				Hits: []struct {
					Source releaseInfo `json:"_source"`
				}{
					{Source: releaseInfo{Version: "2.2201", Date: "2023-10-15T12:00:00Z", License: []string{"perl_5"}, Checksum: "abc123"}},
					{Source: releaseInfo{Version: "2.2200", Date: "2023-08-01T12:00:00Z", License: []string{"perl_5"}, Status: "backpan"}},
				},
			},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	reg := New(server.URL, core.DefaultClient())
	versions, err := reg.FetchVersions(context.Background(), "Moose")
	if err != nil {
		t.Fatalf("FetchVersions failed: %v", err)
	}

	if len(versions) != 2 {
		t.Fatalf("expected 2 versions, got %d", len(versions))
	}

	if versions[0].Number != "2.2201" {
		t.Errorf("expected version '2.2201', got %q", versions[0].Number)
	}
	if versions[0].Status != core.StatusNone {
		t.Errorf("expected no status for first version, got %q", versions[0].Status)
	}
	if versions[0].Integrity != "sha256-abc123" {
		t.Errorf("unexpected integrity: %q", versions[0].Integrity)
	}

	if versions[1].Status != core.StatusYanked {
		t.Errorf("expected yanked status for backpan version, got %q", versions[1].Status)
	}
}

func TestFetchDependencies(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	type dep struct {
		scope    core.Scope
		optional bool
		req      string
	}
	collect := func(version string) map[string]dep {
		deps, err := reg.FetchDependencies(context.Background(), "Moose", version)
		if err != nil {
			t.Fatalf("FetchDependencies(%s) failed: %v", version, err)
		}
		got := map[string]dep{}
		for _, d := range deps {
			got[d.Name+"/"+string(d.Scope)] = dep{d.Scope, d.Optional, d.Requirements}
		}
		return got
	}

	// 2.4001 is the newest release and 2.2207 an older one. Both are found
	// although /v1/release/Moose-2.4001 answers 404.
	got := collect("2.4001")
	want := map[string]dep{
		"Class::Load/runtime":       {core.Runtime, false, "0.09"},
		"Sub::Exporter/runtime":     {core.Runtime, false, "0.980"},
		"Test::More/test":           {core.Test, false, "0.96"},
		"CPAN::Meta/optional":       {core.Optional, true, "2.120900"},
		"ExtUtils::MakeMaker/build": {core.Build, false, "0"},
		"JSON::PP/optional":         {core.Optional, true, "2.27300"},
		"Algorithm::C3/development": {core.Development, false, "0"},
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("2.4001 %s = %+v, want %+v", k, got[k], w)
		}
	}
	for k := range got {
		if k == "perl/runtime" || k == "perl/build" {
			t.Errorf("perl itself is listed as a dependency: %s", k)
		}
	}

	old := collect("2.2207")
	if _, ok := old["MooseX::MarkAsMethods/development"]; !ok {
		t.Errorf("2.2207 misses a dependency that only that release has: %v", old)
	}
	if _, ok := old["Algorithm::C3/development"]; ok {
		t.Errorf("2.2207 has a dependency of the newer release: %v", old)
	}
}

func TestFetchDependenciesNotFound(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	var notFound *core.NotFoundError
	_, err := reg.FetchDependencies(context.Background(), "Moose", "9.9999")
	if !errors.As(err, &notFound) || notFound.Version != "9.9999" {
		t.Errorf("unknown version err = %v, want NotFoundError for the version", err)
	}
	_, err = reg.FetchDependencies(context.Background(), "No-Such-Dist", "1.0")
	if !errors.As(err, &notFound) {
		t.Errorf("unknown distribution err = %v, want NotFoundError", err)
	}
}

func TestFetchDependenciesOnlyTakesTheExactRelease(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"hits":{"total":3,"hits":[
			{"_source":{"distribution":"Foo","version":"1.0.1","dependency":[{"module":"Wrong::One","phase":"runtime","relationship":"requires","version":"0"}]}},
			{"_source":{"distribution":"Foo-Bar","version":"1.0","dependency":[{"module":"Wrong::Two","phase":"runtime","relationship":"requires","version":"0"}]}},
			{"_source":{"distribution":"Foo","version":"1.0","dependency":[{"module":"Right","phase":"runtime","relationship":"requires","version":"0"}]}}]}}`))
	}))
	defer server.Close()

	deps, err := New(server.URL, core.DefaultClient()).FetchDependencies(context.Background(), "Foo", "1.0")
	if err != nil || len(deps) != 1 || deps[0].Name != "Right" {
		t.Errorf("deps = %+v, %v, want only Right", deps, err)
	}
}

func TestQueryTerm(t *testing.T) {
	tests := map[string]string{
		"2.4001":         `"2.4001"`,
		"1.004_001":      `"1.004_001"`,
		"v1.2.3-TRIAL":   `"v1.2.3-TRIAL"`,
		`a"b`:            `"a\"b"`,
		`a\b`:            `"a\\b"`,
		`1 OR version:2`: `"1 OR version:2"`,
	}
	for in, want := range tests {
		if got := queryTerm(in); got != want {
			t.Errorf("queryTerm(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestFetchDependenciesQuotesTheVersion(t *testing.T) {
	var query string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query().Get("q")
		_, _ = w.Write([]byte(`{"hits":{"total":0,"hits":[]}}`))
	}))
	defer server.Close()

	_, _ = New(server.URL, core.DefaultClient()).FetchDependencies(context.Background(), "Foo::Bar", `1.0" OR distribution:"X`)
	if want := `distribution:"Foo-Bar" AND version:"1.0\" OR distribution:\"X"`; query != want {
		t.Errorf("query = %s, want %s", query, want)
	}
}

func TestFetchMaintainers(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	maintainers, err := reg.FetchMaintainers(context.Background(), "Moose")
	if err != nil {
		t.Fatalf("FetchMaintainers failed: %v", err)
	}
	if len(maintainers) != 1 {
		t.Fatalf("expected 1 maintainer, got %d", len(maintainers))
	}
	m := maintainers[0]
	if m.Login != "ETHER" || m.Name != "Karen Etheridge" || m.Email != "ether@cpan.org" || m.URL != "https://github.com/karenetheridge" {
		t.Errorf("maintainer = %+v", m)
	}
}

func TestFetchMaintainersWithoutAuthorRecord(t *testing.T) {
	// The author is known from the release even if the author record is missing
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/release/Foo" {
			_, _ = w.Write([]byte(`{"distribution":"Foo","author":"SOMEONE"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	maintainers, err := New(server.URL, core.NewClient(core.WithMaxRetries(0))).FetchMaintainers(context.Background(), "Foo")
	if err != nil || len(maintainers) != 1 || maintainers[0].Login != "SOMEONE" {
		t.Errorf("maintainers = %+v, %v", maintainers, err)
	}
}

func TestNotFound(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	var notFound *core.NotFoundError
	if _, err := reg.FetchPackage(context.Background(), "No-Such-Dist"); !errors.As(err, &notFound) {
		t.Errorf("FetchPackage err = %v, want NotFoundError", err)
	}
	if _, err := reg.FetchMaintainers(context.Background(), "No-Such-Dist"); !errors.As(err, &notFound) {
		t.Errorf("FetchMaintainers err = %v, want NotFoundError", err)
	}
}

func TestURLBuilder(t *testing.T) {
	reg := New("https://fastapi.metacpan.org", nil)
	urls := reg.URLs()

	tests := []struct {
		name     string
		fn       func() string
		expected string
	}{
		{"registry_no_version", func() string { return urls.Registry("Moose", "") }, "https://metacpan.org/dist/Moose"},
		{"documentation", func() string { return urls.Documentation("Moose", "2.2201") }, "https://metacpan.org/pod/release/Moose-2.2201/Moose"},
		{"documentation_module", func() string { return urls.Documentation("DBIx::Class", "") }, "https://metacpan.org/pod/DBIx::Class"},
		{"purl", func() string { return urls.PURL("Moose", "2.2201") }, "pkg:cpan/Moose@2.2201"},
		{"purl_with_colons", func() string { return urls.PURL("DBIx::Class", "0.08") }, "pkg:cpan/DBIx-Class@0.08"},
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
	if reg.Ecosystem() != "cpan" {
		t.Errorf("expected ecosystem 'cpan', got %q", reg.Ecosystem())
	}
}

// recorder serves one canned answer per path and logs what was asked for.
func recorder(t *testing.T, answers map[string]string) (*Registry, *[]string) {
	t.Helper()
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		body, ok := answers[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return New(server.URL, core.NewClient(core.WithMaxRetries(0))), &paths
}

func TestMissingDistributionNameIsNotLookedUpAsAModule(t *testing.T) {
	reg, paths := recorder(t, nil)

	var notFound *core.NotFoundError
	if _, err := reg.FetchPackage(context.Background(), "No-Such-Dist"); !errors.As(err, &notFound) {
		t.Errorf("err = %v, want NotFoundError", err)
	}
	if !slices.Equal(*paths, []string{"/v1/release/No-Such-Dist"}) {
		t.Errorf("requests = %v, want only the release", *paths)
	}
}

func TestModuleWithoutDistributionIsNotFound(t *testing.T) {
	reg, paths := recorder(t, map[string]string{"/v1/module/Foo::Bar": `{"name":"Bar.pm","distribution":""}`})

	var notFound *core.NotFoundError
	if _, err := reg.FetchPackage(context.Background(), "Foo::Bar"); !errors.As(err, &notFound) {
		t.Errorf("err = %v, want NotFoundError", err)
	}
	want := []string{"/v1/release/Foo-Bar", "/v1/module/Foo::Bar"}
	if !slices.Equal(*paths, want) {
		t.Errorf("requests = %v, want %v and no request for an empty distribution", *paths, want)
	}
}

func TestSingleWordModuleIsLookedUpAsAModule(t *testing.T) {
	release, err := os.ReadFile(filepath.Join("testdata", "release.libwww-perl.json"))
	if err != nil {
		t.Fatal(err)
	}
	reg, paths := recorder(t, map[string]string{
		"/v1/module/LWP":          `{"name":"LWP.pm","distribution":"libwww-perl"}`,
		"/v1/release/libwww-perl": string(release),
	})

	pkg, err := reg.FetchPackage(context.Background(), "LWP")
	if err != nil || pkg.Name != "libwww-perl" {
		t.Fatalf("FetchPackage(LWP) = %+v, %v, want libwww-perl", pkg, err)
	}
	want := []string{"/v1/release/LWP", "/v1/module/LWP", "/v1/release/libwww-perl"}
	if !slices.Equal(*paths, want) {
		t.Errorf("requests = %v, want %v", *paths, want)
	}
}
