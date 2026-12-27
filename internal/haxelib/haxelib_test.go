package haxelib

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/git-pkgs/registries/internal/core"
)

// newFixtureServer stands in for lib.haxe.org. The remoting replies and
// haxelib.json files in testdata were recorded from it, and a remoting call is
// only answered when its __x value is exactly what the real server accepts.
func newFixtureServer(t *testing.T) *httptest.Server {
	t.Helper()
	infos := map[string]string{
		"ay3:apiy5:infoshay5:hxcpph":  "hxcpp.hxr",
		"ay3:apiy5:infoshay6:openflh": "openfl.hxr",
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/3.0/index.n":
			if r.Header.Get("X-Haxe-Remoting") != "1" {
				_, _ = w.Write([]byte("Uncaught exception - Invalid remoting call"))
				return
			}
			call := r.URL.Query().Get("__x")
			file, ok := infos[call]
			if !ok {
				if call == "ay3:apiy5:infoshay12:nonexistent9h" {
					_, _ = w.Write([]byte("hxrxy40:No%20such%20Project%20%3A%20nonexistent9"))
					return
				}
				_, _ = w.Write([]byte("hxrxy38:Invalid%20char%20%20at%20position%2027"))
				return
			}
			data, err := os.ReadFile(filepath.Join("testdata", file))
			if err != nil {
				t.Error(err)
			}
			_, _ = w.Write(data)
		case "/p/flixel-addons/3.3.2/raw-files/haxelib.json":
			serveFile(t, w, "flixel-addons-3.3.2.haxelib.json")
		case "/p/openfl/9.5.3/raw-files/haxelib.json":
			serveFile(t, w, "openfl-9.5.3.haxelib.json")
		default:
			if strings.HasSuffix(r.URL.Path, "/raw-files/haxelib.json") {
				// What lib.haxe.org sends for a package or version it does not have.
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("<html><head><title>Failed to read haxelib.json from openfl (99.99.99) zip</title></head></html>"))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func serveFile(t *testing.T, w http.ResponseWriter, name string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Error(err)
	}
	_, _ = w.Write(data)
}

func TestFetchPackage(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	pkg, err := reg.FetchPackage(context.Background(), "hxcpp")
	if err != nil {
		t.Fatalf("FetchPackage failed: %v", err)
	}
	if pkg.Name != "hxcpp" || pkg.Licenses != "BSD" || pkg.LatestVersion != "4.3.2" {
		t.Errorf("FetchPackage(hxcpp) = %+v", pkg)
	}
	if pkg.Repository != "https://github.com/HaxeFoundation/hxcpp" {
		t.Errorf("Repository = %q", pkg.Repository)
	}
	if len(pkg.Keywords) != 3 || pkg.Keywords[0] != "cpp" {
		t.Errorf("Keywords = %v", pkg.Keywords)
	}
	if pkg.Metadata["owner"] != "gamehaxe" {
		t.Errorf("owner = %v", pkg.Metadata["owner"])
	}
}

func TestFetchPackageDoesNotUseNonForgeWebsiteAsRepository(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	// The openfl website is www.openfl.org, which is not a source repository.
	pkg, err := reg.FetchPackage(context.Background(), "openfl")
	if err != nil {
		t.Fatalf("FetchPackage failed: %v", err)
	}
	if pkg.Homepage != "http://www.openfl.org" || pkg.Repository != "" {
		t.Errorf("Homepage = %q, Repository = %q", pkg.Homepage, pkg.Repository)
	}
	if pkg.Description != "The \"Open Flash Library\" for fast 2D development" {
		t.Errorf("Description = %q", pkg.Description)
	}
}

func TestFetchVersions(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	versions, err := reg.FetchVersions(context.Background(), "openfl")
	if err != nil {
		t.Fatalf("FetchVersions failed: %v", err)
	}
	if len(versions) != 180 {
		t.Fatalf("got %d versions, want 180", len(versions))
	}
	if versions[0].Number != "9.5.3" || versions[len(versions)-1].Number != "1.0.0-rc.1" {
		t.Errorf("order is %s ... %s, want newest first", versions[0].Number, versions[len(versions)-1].Number)
	}
	if want := time.Date(2026, 12, 25, 7, 15, 40, 0, time.UTC); !versions[0].PublishedAt.Equal(want) {
		t.Errorf("PublishedAt = %v, want %v", versions[0].PublishedAt, want)
	}
	if versions[0].Licenses != "MIT" || versions[0].Metadata["comments"] != "Various bug fixes" {
		t.Errorf("version = %+v", versions[0])
	}
}

func TestFetchDependencies(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	deps, err := reg.FetchDependencies(context.Background(), "flixel-addons", "3.3.2")
	if err != nil {
		t.Fatalf("FetchDependencies failed: %v", err)
	}
	if len(deps) != 1 || deps[0].Name != "flixel" || deps[0].Requirements != "" || deps[0].Scope != core.Runtime {
		t.Errorf("deps = %+v, want flixel", deps)
	}

	deps, err = reg.FetchDependencies(context.Background(), "openfl", "9.5.3")
	if err != nil || len(deps) != 0 {
		t.Errorf("openfl deps = %+v, %v, want none", deps, err)
	}
}

func TestFetchMaintainers(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	maintainers, err := reg.FetchMaintainers(context.Background(), "openfl")
	if err != nil {
		t.Fatalf("FetchMaintainers failed: %v", err)
	}
	if len(maintainers) != 3 {
		t.Fatalf("maintainers = %+v, want the owner and two contributors", maintainers)
	}
	if maintainers[0].Login != "singmajesty" || maintainers[0].Role != "owner" {
		t.Errorf("first = %+v, want the owner", maintainers[0])
	}
	if maintainers[1].Login != "bowlerhat" || maintainers[1].Name != "Bowler Hat LLC" || maintainers[1].Role != "contributor" {
		t.Errorf("second = %+v", maintainers[1])
	}
}

func TestNotFound(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	var notFound *core.NotFoundError
	if _, err := reg.FetchPackage(context.Background(), "nonexistent9"); !errors.As(err, &notFound) {
		t.Errorf("FetchPackage err = %v, want NotFoundError", err)
	}
	if _, err := reg.FetchVersions(context.Background(), "nonexistent9"); !errors.As(err, &notFound) {
		t.Errorf("FetchVersions err = %v, want NotFoundError", err)
	}
	if _, err := reg.FetchDependencies(context.Background(), "openfl", "99.99.99"); !errors.As(err, &notFound) {
		t.Errorf("FetchDependencies err = %v, want NotFoundError for an unknown version", err)
	}
	if _, err := reg.FetchDependencies(context.Background(), "nonexistent9", "1.0.0"); !errors.As(err, &notFound) {
		t.Errorf("FetchDependencies err = %v, want NotFoundError for an unknown package", err)
	}
}

func TestFetchDependenciesKeepsTheErrorOfAPublishedVersion(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	// 9.5.2 is in the version list of openfl, but its manifest answers 500.
	_, err := reg.FetchDependencies(context.Background(), "openfl", "9.5.2")
	var httpErr *core.HTTPError
	var notFound *core.NotFoundError
	if !errors.As(err, &httpErr) || errors.As(err, &notFound) {
		t.Errorf("err = %v, want the HTTP error and not NotFoundError", err)
	}
}

func TestURLBuilder(t *testing.T) {
	reg := New("https://lib.haxe.org", nil)
	urls := reg.URLs()

	tests := []struct {
		name     string
		fn       func() string
		expected string
	}{
		{"registry", func() string { return urls.Registry("openfl", "9.2.0") }, "https://lib.haxe.org/p/openfl/9.2.0"},
		{"registry_no_version", func() string { return urls.Registry("openfl", "") }, "https://lib.haxe.org/p/openfl"},
		{"download", func() string { return urls.Download("openfl", "9.2.0") }, "https://lib.haxe.org/files/openfl-9.2.0.zip"},
		{"purl", func() string { return urls.PURL("openfl", "9.2.0") }, "pkg:haxelib/openfl@9.2.0"},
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
	if reg.Ecosystem() != "haxelib" {
		t.Errorf("expected ecosystem 'haxelib', got %q", reg.Ecosystem())
	}
}
