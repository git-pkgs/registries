package dub

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/git-pkgs/registries/internal/core"
)

// newFixtureServer stands in for code.dlang.org. The files in testdata are
// the /api/packages/{name}/info responses of vibe-d and diet-ng, recorded from
// it, with the versions cut down to a few and the fields to those the adapter
// reads. Like the real service it answers 404 on /api/packages/{name}.
func newFixtureServer(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var name string
		switch r.URL.Path {
		case "/api/packages/vibe-d/info":
			name = "vibe-d"
		case "/api/packages/diet-ng/info":
			name = "diet-ng"
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"statusMessage":"Package/Version not found"}`))
			return
		}
		data, err := os.ReadFile(filepath.Join("testdata", name+".info.json"))
		if err != nil {
			t.Error(err)
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestFetchPackage(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	pkg, err := reg.FetchPackage(context.Background(), "vibe-d")
	if err != nil {
		t.Fatalf("FetchPackage failed: %v", err)
	}
	if pkg.Name != "vibe-d" || pkg.Licenses != "MIT" {
		t.Errorf("FetchPackage(vibe-d) = %+v", pkg)
	}
	// The description and homepage are on the versions, and the newest release
	// describes the package, not the branch or the old alpha.
	if pkg.Description != "Event driven web and concurrency framework" || pkg.Homepage != "https://vibed.org/" || pkg.LatestVersion != "0.10.7" {
		t.Errorf("Description = %q, Homepage = %q, LatestVersion = %q", pkg.Description, pkg.Homepage, pkg.LatestVersion)
	}
	if pkg.Repository != "https://github.com/vibe-d/vibe.d" {
		t.Errorf("Repository = %q", pkg.Repository)
	}
	if len(pkg.Keywords) != 4 || pkg.Keywords[0] != "library.web.framework" {
		t.Errorf("Keywords = %v", pkg.Keywords)
	}
	if pkg.Metadata["documentation_url"] != "https://vibed.org/docs" {
		t.Errorf("documentation_url = %v", pkg.Metadata["documentation_url"])
	}

	pkg, err = reg.FetchPackage(context.Background(), "diet-ng")
	if err != nil || pkg.Description != "Next generation Diet template compiler." || pkg.LatestVersion != "1.8.4" || pkg.Repository != "https://github.com/rejectedsoftware/diet-ng" {
		t.Errorf("FetchPackage(diet-ng) = %+v, %v", pkg, err)
	}
}

func TestRepositoryURL(t *testing.T) {
	tests := []struct {
		repo repository
		want string
	}{
		{repository{"github", "vibe-d", "vibe.d"}, "https://github.com/vibe-d/vibe.d"},
		{repository{"gitlab", "szabobogdan3", "trial"}, "https://gitlab.com/szabobogdan3/trial"},
		{repository{"bitbucket", "denis-sh", "unstandard"}, "https://bitbucket.org/denis-sh/unstandard"},
		{repository{"forgejo", "ZILtoid1991", "pixelperfectengine"}, "https://codeberg.org/ZILtoid1991/pixelperfectengine"},
		{repository{"unknown", "o", "p"}, ""},
		{repository{"github", "", "p"}, ""},
		{repository{"github", "o", ""}, ""},
		{repository{}, ""},
	}
	for _, tt := range tests {
		if got := tt.repo.url(); got != tt.want {
			t.Errorf("%+v.url() = %q, want %q", tt.repo, got, tt.want)
		}
	}
}

func TestFetchPackageDoesNotUseNonForgeHomepageAsRepository(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"name":"p","repository":{"kind":"other","owner":"o","project":"p"},"versions":[{"version":"1.0.0","homepage":"https://example.com/p"}]}`))
	}))
	defer server.Close()

	pkg, err := New(server.URL, core.DefaultClient()).FetchPackage(context.Background(), "p")
	if err != nil {
		t.Fatalf("FetchPackage failed: %v", err)
	}
	if pkg.Homepage != "https://example.com/p" || pkg.Repository != "" {
		t.Errorf("Homepage = %q, Repository = %q", pkg.Homepage, pkg.Repository)
	}
}

func TestFetchVersions(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	versions, err := reg.FetchVersions(context.Background(), "vibe-d")
	if err != nil {
		t.Fatalf("FetchVersions failed: %v", err)
	}
	var got []string
	for _, v := range versions {
		got = append(got, v.Number)
		if v.Licenses != "MIT" {
			t.Errorf("version %s has license %q", v.Number, v.Licenses)
		}
	}
	want := []string{"~http2-botan", "~master", "0.7.26-alpha.1", "0.10.5", "0.10.6", "0.10.7"}
	if !slices.Equal(got, want) {
		t.Errorf("versions = %v, want %v", got, want)
	}
	if want := time.Date(2026, 11, 27, 10, 59, 42, 0, time.UTC); !versions[5].PublishedAt.Equal(want) {
		t.Errorf("PublishedAt = %v, want %v", versions[5].PublishedAt, want)
	}
}

func TestFetchDependencies(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	tests := []struct {
		version string
		want    map[string]string
	}{
		// A plain string, an object with the version in it, and subpackages.
		{"~http2-botan", map[string]string{"libhttp2": "~>0.2.3"}},
		{"0.7.26-alpha.1", map[string]string{"botan": "~>1.12.0", "openssl": ">=1.0.0+1.0.0e"}},
		{"0.10.7", map[string]string{"vibe-d:http": "*", "vibe-d:mail": "*", "vibe-d:mongodb": "*", "vibe-d:redis": "*", "vibe-d:utils": "*", "vibe-d:web": "*"}},
	}
	for _, tt := range tests {
		deps, err := reg.FetchDependencies(context.Background(), "vibe-d", tt.version)
		if err != nil {
			t.Errorf("FetchDependencies(%s) failed: %v", tt.version, err)
			continue
		}
		got := map[string]string{}
		var names []string
		for _, d := range deps {
			got[d.Name] = d.Requirements
			names = append(names, d.Name)
			// Only botan is declared optional, in the second version.
			if wantOptional := tt.version == "0.7.26-alpha.1" && d.Name == "botan"; d.Optional != wantOptional {
				t.Errorf("%s of %s: Optional = %v, want %v", d.Name, tt.version, d.Optional, wantOptional)
			}
			if d.Scope != core.Runtime {
				t.Errorf("%s has scope %q", d.Name, d.Scope)
			}
		}
		if len(got) != len(tt.want) {
			t.Errorf("FetchDependencies(%s) = %v, want %v", tt.version, got, tt.want)
		}
		for name, requirements := range tt.want {
			if got[name] != requirements {
				t.Errorf("FetchDependencies(%s)[%s] = %q, want %q", tt.version, name, got[name], requirements)
			}
		}
		if !slices.IsSorted(names) {
			t.Errorf("dependencies of %s are not sorted: %v", tt.version, names)
		}
	}

	deps, err := reg.FetchDependencies(context.Background(), "diet-ng", "1.8.4")
	if err != nil || len(deps) != 0 {
		t.Errorf("diet-ng deps = %+v, %v, want none", deps, err)
	}
}

func TestNotFound(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	var notFound *core.NotFoundError
	if _, err := reg.FetchPackage(context.Background(), "nonexistent"); !errors.As(err, &notFound) {
		t.Errorf("FetchPackage err = %v, want NotFoundError", err)
	}
	if _, err := reg.FetchVersions(context.Background(), "nonexistent"); !errors.As(err, &notFound) {
		t.Errorf("FetchVersions err = %v, want NotFoundError", err)
	}
	if _, err := reg.FetchDependencies(context.Background(), "vibe-d", "9.9.9"); !errors.As(err, &notFound) {
		t.Errorf("FetchDependencies err = %v, want NotFoundError for an unknown version", err)
	}
}

func TestFetchMaintainers(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	maintainers, err := reg.FetchMaintainers(context.Background(), "vibe-d")
	if err != nil {
		t.Fatalf("FetchMaintainers failed: %v", err)
	}
	if len(maintainers) != 1 || maintainers[0].Login != "4fb7e76ac2f9e3834c000000" {
		t.Errorf("maintainers = %+v", maintainers)
	}
}

func TestURLBuilder(t *testing.T) {
	reg := New("https://code.dlang.org", nil)
	urls := reg.URLs()

	tests := []struct {
		name     string
		fn       func() string
		expected string
	}{
		{"registry", func() string { return urls.Registry("vibe-d", "0.9.5") }, "https://code.dlang.org/packages/vibe-d/0.9.5"},
		{"registry_no_version", func() string { return urls.Registry("vibe-d", "") }, "https://code.dlang.org/packages/vibe-d"},
		{"download", func() string { return urls.Download("vibe-d", "0.9.5") }, "https://code.dlang.org/packages/vibe-d/0.9.5.zip"},
		{"purl", func() string { return urls.PURL("vibe-d", "0.9.5") }, "pkg:dub/vibe-d@0.9.5"},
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
	if reg.Ecosystem() != "dub" {
		t.Errorf("expected ecosystem 'dub', got %q", reg.Ecosystem())
	}
}

func serveInfo(t *testing.T, body string) *Registry {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return New(server.URL, core.DefaultClient())
}

func TestLatestSkipsBranches(t *testing.T) {
	// A branch is listed after the release and its name compares as newer.
	reg := serveInfo(t, `{"name":"p","versions":[
		{"version":"1.0.0","description":"release","license":"MIT"},
		{"version":"~zzz","description":"branch","license":"GPL"}]}`)
	pkg, err := reg.FetchPackage(context.Background(), "p")
	if err != nil {
		t.Fatal(err)
	}
	if pkg.LatestVersion != "1.0.0" || pkg.Description != "release" || pkg.Licenses != "MIT" {
		t.Errorf("FetchPackage = %+v, want the release", pkg)
	}
}

func TestLatestFallsBackToABranch(t *testing.T) {
	reg := serveInfo(t, `{"name":"p","versions":[
		{"version":"~old","description":"first"},
		{"version":"~master","description":"last"}]}`)
	pkg, err := reg.FetchPackage(context.Background(), "p")
	if err != nil {
		t.Fatal(err)
	}
	if pkg.LatestVersion != "~master" || pkg.Description != "last" {
		t.Errorf("FetchPackage = %+v, want the last branch", pkg)
	}

	reg = serveInfo(t, `{"name":"p","versions":[]}`)
	pkg, err = reg.FetchPackage(context.Background(), "p")
	if err != nil || pkg.LatestVersion != "" || pkg.Name != "p" {
		t.Errorf("FetchPackage with no versions = %+v, %v", pkg, err)
	}
}

func TestOptionalDependencies(t *testing.T) {
	reg := serveInfo(t, `{"name":"p","versions":[{"version":"1.0.0","dependencies":{
		"plain":"~>1.0",
		"required":{"version":"~>2.0"},
		"explicit":{"version":"~>3.0","optional":false},
		"optional":{"version":"~>4.0","optional":true}}}]}`)
	deps, err := reg.FetchDependencies(context.Background(), "p", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, d := range deps {
		got[d.Name] = d.Optional
	}
	want := map[string]bool{"plain": false, "required": false, "explicit": false, "optional": true}
	for name, optional := range want {
		if got[name] != optional {
			t.Errorf("%s: Optional = %v, want %v", name, got[name], optional)
		}
	}
	if len(got) != len(want) {
		t.Errorf("deps = %v", got)
	}
}
