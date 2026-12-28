package luarocks

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/git-pkgs/registries/internal/core"
)

// newFixtureServer serves the files in testdata, recorded from luarocks.org,
// and counts the requests for the manifest.
func newFixtureServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var manifests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/manifest.json" {
			manifests.Add(1)
		}
		data, err := os.ReadFile(filepath.Join("testdata", filepath.Base(r.URL.Path)))
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(server.Close)
	return server, &manifests
}

func TestFetchPackage(t *testing.T) {
	server, _ := newFixtureServer(t)
	reg := New(server.URL, core.DefaultClient())

	tests := []struct {
		name, want, description, homepage, repository, license, latest string
	}{
		{"luasocket", "luasocket", "Network support for the Lua language", "https://github.com/lunarmodules/luasocket", "https://github.com/lunarmodules/luasocket", "MIT", "3.1.0-1"},
		{"dkjson", "dkjson", "David Kolf's JSON module for Lua", "https://dkolf.de/dkjson-lua/", "", "MIT/X11", "2.11-1"},
		{"DKJSON", "dkjson", "David Kolf's JSON module for Lua", "https://dkolf.de/dkjson-lua/", "", "MIT/X11", "2.11-1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pkg, err := reg.FetchPackage(context.Background(), tt.name)
			if err != nil {
				t.Fatalf("FetchPackage failed: %v", err)
			}
			if pkg.Name != tt.want || pkg.Description != tt.description || pkg.Homepage != tt.homepage ||
				pkg.Repository != tt.repository || pkg.Licenses != tt.license || pkg.LatestVersion != tt.latest {
				t.Errorf("FetchPackage(%s) = %+v", tt.name, pkg)
			}
		})
	}
}

func TestFetchPackageWithComputedRockspecFields(t *testing.T) {
	server, _ := newFixtureServer(t)
	reg := New(server.URL, core.DefaultClient())

	// The penlight rockspec computes its package and version from locals and
	// builds its homepage in code, so only the plain fields are read.
	pkg, err := reg.FetchPackage(context.Background(), "penlight")
	if err != nil {
		t.Fatalf("FetchPackage failed: %v", err)
	}
	if pkg.Name != "penlight" || pkg.LatestVersion != "1.15.0-1" || pkg.Licenses != "MIT/X11" {
		t.Errorf("FetchPackage(penlight) = %+v", pkg)
	}
	if len(pkg.Maintainers) != 1 || pkg.Maintainers[0].Email != "thijs@thijsschreijer.nl" || pkg.Maintainers[0].Login != "" {
		t.Errorf("Maintainers = %+v", pkg.Maintainers)
	}
}

func TestFetchVersions(t *testing.T) {
	server, _ := newFixtureServer(t)
	reg := New(server.URL, core.DefaultClient())

	tests := []struct {
		name string
		want []string
	}{
		{"luasocket", []string{"3.1.0-1", "3.0.0-1", "3.0rc1-2", "3.0rc1-1", "2.0.2-6", "2.0.2-5", "2.0.2-4", "2.0.2-3", "2.0.2-2", "2.0.2-1", "2.0.1-3", "2.0.1-2"}},
		{"dkjson", []string{"2.11-1", "2.10-1", "2.9-1", "2.8-2", "2.8-1", "2.7-1", "2.6-1", "2.5-3", "2.5-2", "2.5-1", "2.4-1", "2.3-1", "2.2-1", "2.1-1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			versions, err := reg.FetchVersions(context.Background(), tt.name)
			if err != nil {
				t.Fatalf("FetchVersions failed: %v", err)
			}
			var got []string
			for _, v := range versions {
				got = append(got, v.Number)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("versions = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFetchDependencies(t *testing.T) {
	server, _ := newFixtureServer(t)
	reg := New(server.URL, core.DefaultClient())

	deps, err := reg.FetchDependencies(context.Background(), "penlight", "1.15.0-1")
	if err != nil {
		t.Fatalf("FetchDependencies failed: %v", err)
	}
	if len(deps) != 1 || deps[0].Name != "luafilesystem" || deps[0].Scope != core.Runtime {
		t.Errorf("deps = %+v, want luafilesystem", deps)
	}

	// The lua dependency is the interpreter, not a package.
	deps, err = reg.FetchDependencies(context.Background(), "luasocket", "3.1.0-1")
	if err != nil || len(deps) != 0 {
		t.Errorf("luasocket deps = %+v, %v, want none", deps, err)
	}
}

func TestFetchMaintainers(t *testing.T) {
	server, _ := newFixtureServer(t)
	reg := New(server.URL, core.DefaultClient())

	maintainers, err := reg.FetchMaintainers(context.Background(), "penlight")
	if err != nil || len(maintainers) != 1 || maintainers[0].Email != "thijs@thijsschreijer.nl" || maintainers[0].Login != "" {
		t.Errorf("penlight maintainers = %+v, %v", maintainers, err)
	}
	maintainers, err = reg.FetchMaintainers(context.Background(), "dkjson")
	if err != nil || len(maintainers) != 0 {
		t.Errorf("dkjson maintainers = %+v, %v, want none", maintainers, err)
	}
}

func TestNotFound(t *testing.T) {
	server, _ := newFixtureServer(t)
	reg := New(server.URL, core.DefaultClient())

	var notFound *core.NotFoundError
	if _, err := reg.FetchPackage(context.Background(), "nonexistent"); !errors.As(err, &notFound) {
		t.Errorf("FetchPackage err = %v, want NotFoundError", err)
	}
	if _, err := reg.FetchVersions(context.Background(), "nonexistent"); !errors.As(err, &notFound) {
		t.Errorf("FetchVersions err = %v, want NotFoundError", err)
	}
	if _, err := reg.FetchDependencies(context.Background(), "luasocket", "9.9.9-1"); !errors.As(err, &notFound) {
		t.Errorf("FetchDependencies err = %v, want NotFoundError for an unknown version", err)
	}
}

func TestManifestIsFetchedOnce(t *testing.T) {
	server, manifests := newFixtureServer(t)
	reg := New(server.URL, core.DefaultClient())

	for _, name := range []string{"luasocket", "dkjson"} {
		if _, err := reg.FetchVersions(context.Background(), name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := reg.FetchPackage(context.Background(), "luasocket"); err != nil {
		t.Fatal(err)
	}
	if got := manifests.Load(); got != 1 {
		t.Errorf("manifest fetched %d times, want 1", got)
	}
}

func TestParseDependency(t *testing.T) {
	tests := []struct {
		input string
		name  string
		req   string
	}{
		{"lua >= 5.1", "lua", ">= 5.1"},
		{"lpeg", "lpeg", ""},
		{"luasocket >= 3.0", "luasocket", ">= 3.0"},
		{"luafilesystem >= 1.5, < 2", "luafilesystem", ">= 1.5, < 2"},
	}

	for _, tt := range tests {
		name, req := parseDependency(tt.input)
		if name != tt.name || req != tt.req {
			t.Errorf("parseDependency(%q) = (%q, %q), want (%q, %q)",
				tt.input, name, req, tt.name, tt.req)
		}
	}
}

func TestURLBuilder(t *testing.T) {
	reg := New("https://luarocks.org", nil)
	urls := reg.URLs()

	tests := []struct {
		name     string
		fn       func() string
		expected string
	}{
		{"registry", func() string { return urls.Registry("luasocket", "3.1.0-1") }, "https://luarocks.org/modules/luasocket/3.1.0-1"},
		{"registry_no_version", func() string { return urls.Registry("luasocket", "") }, "https://luarocks.org/modules/luasocket"},
		{"purl", func() string { return urls.PURL("luasocket", "3.1.0-1") }, "pkg:luarocks/luasocket@3.1.0-1"},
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
	if reg.Ecosystem() != "luarocks" {
		t.Errorf("expected ecosystem 'luarocks', got %q", reg.Ecosystem())
	}
}

func TestRepositoryFallsBackToHomepage(t *testing.T) {
	// A git url that names no owner and repository gives nothing, so the homepage is used.
	spec := &rockspec{
		Source:      rockspecSource{URL: "git+https://example.com"},
		Description: rockspecDescription{Homepage: "https://github.com/o/r"},
	}
	if got := repositoryOf(spec); got != "https://github.com/o/r" {
		t.Errorf("repositoryOf = %q, want the homepage", got)
	}
	for _, url := range []string{"https://github.com/o/r/archive/v1.0.tar.gz", "https://github.com/o/r/archive/v1.0.zip", "https://github.com/o/r/archive/v1.0.tar.bz2"} {
		spec := &rockspec{Source: rockspecSource{URL: url}, Description: rockspecDescription{Homepage: "https://project.example"}}
		if got := repositoryOf(spec); got != "https://github.com/o/r" {
			t.Errorf("repositoryOf(%s) = %q, want the forge repository", url, got)
		}
	}
	if got := repositoryOf(&rockspec{Source: rockspecSource{URL: "hg+https://bitbucket.org/o/r"}}); got != "https://bitbucket.org/o/r" {
		t.Errorf("repositoryOf(hg+) = %q", got)
	}
	if got := repositoryOf(&rockspec{Source: rockspecSource{URL: "https://example.org/pkg-1.0.tar.gz"}}); got != "" {
		t.Errorf("repositoryOf(tarball) = %q, want none", got)
	}
}

func TestParseMaintainer(t *testing.T) {
	tests := map[string]core.Maintainer{
		"Gary V. Vaughan <gary@vaughan.pe>": {Name: "Gary V. Vaughan", Email: "gary@vaughan.pe"},
		"thijs@thijsschreijer.nl":           {Email: "thijs@thijsschreijer.nl"},
		"Just A Name":                       {Name: "Just A Name"},
		"Name <not an address>":             {Name: "Name <not an address>"},
	}
	for value, want := range tests {
		if got := parseMaintainer(value); got != want {
			t.Errorf("parseMaintainer(%q) = %+v, want %+v", value, got, want)
		}
	}
}

func TestFetchPackageReadsLabelsAsKeywords(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			_, _ = w.Write([]byte(`{"repository":{"labelled":{"1.0-1":[{"arch":"rockspec"}]}}}`))
		case "/labelled-1.0-1.rockspec":
			_, _ = w.Write([]byte(`package = "labelled"
description = { summary = "A", labels = { "json", "parser" } }`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	pkg, err := New(server.URL, core.DefaultClient()).FetchPackage(context.Background(), "labelled")
	if err != nil || !slices.Equal(pkg.Keywords, []string{"json", "parser"}) {
		t.Errorf("FetchPackage = %+v, %v, want the labels as keywords", pkg, err)
	}
}
