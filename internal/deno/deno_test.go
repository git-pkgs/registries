package deno

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/git-pkgs/registries/internal/core"
)

// newFixtureServer stands in for cdn.deno.land. The files in testdata were
// recorded from it, with the versions cut down to a few and the file listing
// of each release to two entries. Like the CDN it answers 404 for anything else.
func newFixtureServer(t *testing.T) *httptest.Server {
	t.Helper()
	files := map[string]string{
		"/oak/meta/versions.json":              "oak.versions.json",
		"/oak/versions/v17.2.0/meta/meta.json": "oak-v17.2.0.meta.json",
		"/std/meta/versions.json":              "std.versions.json",
		"/std/versions/0.224.0/meta/meta.json": "std-0.224.0.meta.json",
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		file, ok := files[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("Not Found"))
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

func TestFetchPackage(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	pkg, err := reg.FetchPackage(context.Background(), "oak")
	if err != nil {
		t.Fatalf("FetchPackage failed: %v", err)
	}
	if pkg.Name != "oak" || pkg.LatestVersion != "v17.2.0" {
		t.Errorf("Name = %q, LatestVersion = %q", pkg.Name, pkg.LatestVersion)
	}
	if pkg.Repository != "https://github.com/oakserver/oak" {
		t.Errorf("unexpected repository: %q", pkg.Repository)
	}
	if pkg.Homepage != "https://deno.land/x/oak" {
		t.Errorf("unexpected homepage: %q", pkg.Homepage)
	}
	if pkg.Metadata["upload_type"] != "github" {
		t.Errorf("upload_type = %v", pkg.Metadata["upload_type"])
	}

	pkg, err = reg.FetchPackage(context.Background(), "std")
	if err != nil || pkg.LatestVersion != "0.224.0" || pkg.Repository != "https://github.com/denoland/deno_std" {
		t.Errorf("FetchPackage(std) = %+v, %v", pkg, err)
	}
}

func TestFetchPackageWithoutReleaseMetadata(t *testing.T) {
	// The module lists a latest release whose metadata is gone.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/m/meta/versions.json" {
			_, _ = w.Write([]byte(`{"latest":"1.0.0","versions":["1.0.0"]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	pkg, err := New(server.URL, core.DefaultClient()).FetchPackage(context.Background(), "m")
	if err != nil {
		t.Fatalf("FetchPackage failed: %v", err)
	}
	if pkg.Name != "m" || pkg.LatestVersion != "1.0.0" || pkg.Repository != "" {
		t.Errorf("FetchPackage = %+v", pkg)
	}
}

func TestFetchVersions(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	versions, err := reg.FetchVersions(context.Background(), "oak")
	if err != nil {
		t.Fatalf("FetchVersions failed: %v", err)
	}
	var got []string
	for _, v := range versions {
		got = append(got, v.Number)
	}
	// As the CDN lists them, with and without the v
	want := []string{"v17.2.0", "v17.1.6", "14.2.0", "v14.1.1", "13.2.4"}
	if !slices.Equal(got, want) {
		t.Errorf("versions = %v, want %v", got, want)
	}
}

func TestMissingModuleIsNotFound(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	var notFound *core.NotFoundError
	if _, err := reg.FetchPackage(context.Background(), "nonexistent"); !errors.As(err, &notFound) {
		t.Errorf("FetchPackage err = %v, want NotFoundError", err)
	}
	if _, err := reg.FetchVersions(context.Background(), "nonexistent"); !errors.As(err, &notFound) {
		t.Errorf("FetchVersions err = %v, want NotFoundError", err)
	}
}

func TestServerErrorIsNotNotFound(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	reg := New(server.URL, core.NewClient(core.WithMaxRetries(0)))

	var notFound *core.NotFoundError
	if _, err := reg.FetchPackage(context.Background(), "oak"); err == nil || errors.As(err, &notFound) {
		t.Errorf("FetchPackage err = %v, want a failure that is not NotFoundError", err)
	}
}

func TestUnreachableHostIsNotNotFound(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	url := server.URL
	server.Close() // nothing listens there any more
	reg := New(url, core.NewClient(core.WithMaxRetries(0)))

	var notFound *core.NotFoundError
	if _, err := reg.FetchVersions(context.Background(), "oak"); err == nil || errors.As(err, &notFound) {
		t.Errorf("FetchVersions err = %v, want a transport error that is not NotFoundError", err)
	}
}

func TestFetchDependencies(t *testing.T) {
	reg := New("", core.DefaultClient())
	deps, err := reg.FetchDependencies(context.Background(), "oak", "12.6.1")
	if err != nil {
		t.Fatalf("FetchDependencies failed: %v", err)
	}

	// Deno doesn't expose dependencies via API
	if len(deps) != 0 {
		t.Errorf("expected 0 dependencies, got %d", len(deps))
	}
}

func TestFetchMaintainers(t *testing.T) {
	reg := New("", nil)
	maintainers, err := reg.FetchMaintainers(context.Background(), "oak")
	if err != nil {
		t.Fatalf("FetchMaintainers failed: %v", err)
	}

	if len(maintainers) != 0 {
		t.Errorf("expected 0 maintainers, got %d", len(maintainers))
	}
}

func TestURLBuilder(t *testing.T) {
	reg := New("https://cdn.deno.land", nil)
	urls := reg.URLs()

	tests := []struct {
		name     string
		fn       func() string
		expected string
	}{
		{"registry", func() string { return urls.Registry("oak", "12.6.1") }, "https://deno.land/x/oak@12.6.1"},
		{"registry_no_version", func() string { return urls.Registry("oak", "") }, "https://deno.land/x/oak"},
		{"download", func() string { return urls.Download("oak", "12.6.1") }, "https://deno.land/x/oak@12.6.1/mod.ts"},
		{"documentation", func() string { return urls.Documentation("oak", "12.6.1") }, "https://deno.land/x/oak@12.6.1"},
		{"purl", func() string { return urls.PURL("oak", "12.6.1") }, "pkg:deno/oak@12.6.1"},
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
	if reg.Ecosystem() != "deno" {
		t.Errorf("expected ecosystem 'deno', got %q", reg.Ecosystem())
	}
}

func TestFetchPackageRepositoryOnlyForGitHub(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/m/meta/versions.json":
			_, _ = w.Write([]byte(`{"latest":"1.0.0","versions":["1.0.0"]}`))
		case "/m/versions/1.0.0/meta/meta.json":
			_, _ = w.Write([]byte(`{"upload_options":{"type":"other","repository":"o/r","ref":"1.0.0"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	pkg, err := New(server.URL, core.DefaultClient()).FetchPackage(context.Background(), "m")
	if err != nil {
		t.Fatalf("FetchPackage failed: %v", err)
	}
	if pkg.Repository != "" {
		t.Errorf("Repository = %q, want none for an upload that is not from GitHub", pkg.Repository)
	}
}

func TestFetchPackageReleaseMetadataFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/m/meta/versions.json" {
			_, _ = w.Write([]byte(`{"latest":"1.0.0","versions":["1.0.0"]}`))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	// A failure to read the release must not look like a package without repository.
	_, err := New(server.URL, core.NewClient(core.WithMaxRetries(0))).FetchPackage(context.Background(), "m")
	var notFound *core.NotFoundError
	if err == nil || errors.As(err, &notFound) {
		t.Errorf("FetchPackage err = %v, want a failure that is not NotFoundError", err)
	}
}

func TestFetchPackageWithoutLatestRequestsNoRelease(t *testing.T) {
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		_, _ = w.Write([]byte(`{"latest":"","versions":[]}`))
	}))
	defer server.Close()

	pkg, err := New(server.URL, core.DefaultClient()).FetchPackage(context.Background(), "m")
	if err != nil || pkg.Name != "m" {
		t.Fatalf("FetchPackage = %+v, %v", pkg, err)
	}
	if !slices.Equal(paths, []string{"/m/meta/versions.json"}) {
		t.Errorf("requests = %v, want only the versions list", paths)
	}
}
