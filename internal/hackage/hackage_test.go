package hackage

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

// newFixtureServer stands in for hackage.haskell.org. The files in testdata
// were recorded from it: preferred.json for aeson (with the versions cut down
// to a few) and text, and the head of the aeson-2.3.3.0 cabal file. Like the
// real server it answers /preferred, without the .json, with an HTML page.
func newFixtureServer(t *testing.T) *httptest.Server {
	t.Helper()
	serve := func(w http.ResponseWriter, file, contentType string) {
		data, err := os.ReadFile(filepath.Join("testdata", file))
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write(data)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/package/aeson/preferred.json", func(w http.ResponseWriter, r *http.Request) {
		serve(w, "aeson.preferred.json", "application/json")
	})
	mux.HandleFunc("/package/text/preferred.json", func(w http.ResponseWriter, r *http.Request) {
		serve(w, "text.preferred.json", "application/json")
	})
	mux.HandleFunc("/package/aeson/preferred", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!DOCTYPE html><html><body>Preferred versions for aeson</body></html>"))
	})
	mux.HandleFunc("/package/aeson-2.3.3.0/aeson.cabal", func(w http.ResponseWriter, r *http.Request) {
		serve(w, "aeson-2.3.3.0.cabal", "text/plain")
	})
	uploads := map[string]string{
		"2.3.3.0":  "2026-11-23T21:23:23Z",
		"0.10.0.0": "2021-10-19T16:08:36Z",
	}
	for v, ts := range uploads {
		mux.HandleFunc("/package/aeson-"+v+"/upload-time", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(ts))
		})
	}

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func TestFetchPackage(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	pkg, err := reg.FetchPackage(context.Background(), "aeson")
	if err != nil {
		t.Fatalf("FetchPackage failed: %v", err)
	}

	// 2.3.3.0 is the newest normal version. 0.10.0.0 is deprecated and older.
	if pkg.Name != "aeson" || pkg.Description != "Fast JSON parsing and encoding" {
		t.Errorf("FetchPackage = %+v", pkg)
	}
	if pkg.Repository != "https://github.com/haskell/aeson" {
		t.Errorf("unexpected repository: %q", pkg.Repository)
	}
	if pkg.Licenses != "BSD-3-Clause" {
		t.Errorf("unexpected licenses: %q", pkg.Licenses)
	}
	if pkg.Homepage != "https://github.com/haskell/aeson" {
		t.Errorf("unexpected homepage: %q", pkg.Homepage)
	}
}

func TestFetchPackageNotFound(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	var notFound *core.NotFoundError
	if _, err := reg.FetchPackage(context.Background(), "nonexistent"); !errors.As(err, &notFound) {
		t.Errorf("FetchPackage err = %v, want NotFoundError", err)
	}
	if _, err := reg.FetchVersions(context.Background(), "nonexistent"); !errors.As(err, &notFound) {
		t.Errorf("FetchVersions err = %v, want NotFoundError", err)
	}
}

func TestFetchVersions(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	versions, err := reg.FetchVersions(context.Background(), "aeson")
	if err != nil {
		t.Fatalf("FetchVersions failed: %v", err)
	}

	var numbers []string
	status := map[string]core.VersionStatus{}
	for _, v := range versions {
		numbers = append(numbers, v.Number)
		status[v.Number] = v.Status
	}
	// Newest first, with the deprecated releases among the others.
	want := []string{"2.3.3.0", "2.3.2.0", "2.2.5.1", "2.1.2.1", "2.0.3.0", "0.10.0.0", "0.8.0.1"}
	if !slices.Equal(numbers, want) {
		t.Errorf("versions = %v, want %v", numbers, want)
	}
	for _, n := range want {
		wantStatus := core.VersionStatus("")
		if n == "0.10.0.0" || n == "0.8.0.1" {
			wantStatus = core.StatusDeprecated
		}
		if status[n] != wantStatus {
			t.Errorf("status of %s = %q, want %q", n, status[n], wantStatus)
		}
	}

	if wantTime := time.Date(2026, 11, 23, 21, 23, 23, 0, time.UTC); !versions[0].PublishedAt.Equal(wantTime) {
		t.Errorf("PublishedAt of %s = %v, want %v", versions[0].Number, versions[0].PublishedAt, wantTime)
	}
	if versions[5].Number != "0.10.0.0" || versions[5].PublishedAt.IsZero() {
		t.Errorf("deprecated version = %+v, want its upload time too", versions[5])
	}
}

func TestFetchVersionsWithoutDeprecated(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	versions, err := reg.FetchVersions(context.Background(), "text")
	if err != nil {
		t.Fatalf("FetchVersions failed: %v", err)
	}
	if len(versions) != 83 || versions[0].Number != "2.1.5" || versions[1].Number != "2.1.4" {
		t.Errorf("got %d versions starting %v", len(versions), versions[0].Number)
	}
	for _, v := range versions {
		if v.Status != "" {
			t.Errorf("version %s has status %q", v.Number, v.Status)
		}
	}
}

func TestFetchDependencies(t *testing.T) {
	mux := http.NewServeMux()

	mux.HandleFunc("/package/aeson-2.2.0.0/aeson.cabal", func(w http.ResponseWriter, r *http.Request) {
		cabal := `name:           aeson
version:        2.2.0.0

library
  build-depends:
    bytestring >= 0.10.4,
    containers >= 0.5.5.1,
    text >= 1.2.3.0,
    transformers >= 0.2.2.0

test-suite tests
  build-depends:
    base,
    aeson,
    QuickCheck >= 2.10
`
		_, _ = w.Write([]byte(cabal))
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	reg := New(server.URL, core.DefaultClient())
	deps, err := reg.FetchDependencies(context.Background(), "aeson", "2.2.0.0")
	if err != nil {
		t.Fatalf("FetchDependencies failed: %v", err)
	}

	// Should have deps (base is filtered out)
	if len(deps) < 4 {
		t.Fatalf("expected at least 4 dependencies, got %d", len(deps))
	}

	nameMap := make(map[string]bool)
	for _, d := range deps {
		nameMap[d.Name] = true
	}

	if !nameMap["bytestring"] {
		t.Error("expected bytestring dependency")
	}
	if !nameMap["containers"] {
		t.Error("expected containers dependency")
	}
	if !nameMap["text"] {
		t.Error("expected text dependency")
	}
	if nameMap["base"] {
		t.Error("base should be filtered out")
	}
}

func TestParseCabalFile(t *testing.T) {
	cabal := `name:           test-package
version:        1.0.0
synopsis:       A test package
description:    This is a longer
                description that spans
                multiple lines.
license:        MIT
homepage:       https://example.com
author:         John Doe
maintainer:     maintainer@example.com
category:       Testing, Development

source-repository head
  type:     git
  location: https://github.com/example/test
`

	info := parseCabalFile(cabal)

	if info.Name != "test-package" {
		t.Errorf("expected name 'test-package', got %q", info.Name)
	}
	if info.Version != "1.0.0" {
		t.Errorf("expected version '1.0.0', got %q", info.Version)
	}
	if info.Synopsis != "A test package" {
		t.Errorf("unexpected synopsis: %q", info.Synopsis)
	}
	if info.License != "MIT" {
		t.Errorf("expected license 'MIT', got %q", info.License)
	}
	if info.SourceRepository != "https://github.com/example/test" {
		t.Errorf("unexpected source repository: %q", info.SourceRepository)
	}
}

func TestParsePreferredVersions(t *testing.T) {
	p, err := parsePreferredVersions([]byte(`{"normal-version":["1.0.0","2.0.0","1.5.0","10.0.0"],"deprecated-version":["0.9","0.10"]}`))
	if err != nil {
		t.Fatal(err)
	}
	// Sorted newest first, numerically and not as text
	if want := []string{"10.0.0", "2.0.0", "1.5.0", "1.0.0"}; !slices.Equal(p.Normal, want) {
		t.Errorf("Normal = %v, want %v", p.Normal, want)
	}
	if want := []string{"0.10", "0.9"}; !slices.Equal(p.Deprecated, want) {
		t.Errorf("Deprecated = %v, want %v", p.Deprecated, want)
	}

	// The HTML page the endpoint without .json serves is not accepted.
	if _, err := parsePreferredVersions([]byte("<!DOCTYPE html><html></html>")); err == nil {
		t.Error("expected an error for HTML")
	}
}

func TestLatestFallsBackToDeprecated(t *testing.T) {
	p, _ := parsePreferredVersions([]byte(`{"normal-version":[],"deprecated-version":["1.0","1.1"]}`))
	if got := latest(p); got != "1.1" {
		t.Errorf("latest = %q, want 1.1", got)
	}
	p, _ = parsePreferredVersions([]byte(`{"normal-version":["1.0"],"deprecated-version":["2.0"]}`))
	if got := latest(p); got != "1.0" {
		t.Errorf("latest = %q, want the normal version 1.0", got)
	}
}

func TestURLBuilder(t *testing.T) {
	reg := New("https://hackage.haskell.org", nil)
	urls := reg.URLs()

	tests := []struct {
		name     string
		fn       func() string
		expected string
	}{
		{"registry", func() string { return urls.Registry("aeson", "2.2.0.0") }, "https://hackage.haskell.org/package/aeson-2.2.0.0"},
		{"download", func() string { return urls.Download("aeson", "2.2.0.0") }, "https://hackage.haskell.org/package/aeson-2.2.0.0/aeson-2.2.0.0.tar.gz"},
		{"documentation", func() string { return urls.Documentation("aeson", "2.2.0.0") }, "https://hackage.haskell.org/package/aeson-2.2.0.0/docs"},
		{"purl", func() string { return urls.PURL("aeson", "2.2.0.0") }, "pkg:hackage/aeson@2.2.0.0"},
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
	if reg.Ecosystem() != "hackage" {
		t.Errorf("expected ecosystem 'hackage', got %q", reg.Ecosystem())
	}
}

func TestPackageWithOnlyDeprecatedVersions(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/package/old/preferred.json", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"deprecated-version":["1.0","1.1"]}`))
	})
	mux.HandleFunc("/package/old-1.1/old.cabal", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("name: old\nversion: 1.1\nsynopsis: Old\nlicense: MIT\n"))
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	reg := New(server.URL, core.DefaultClient())

	pkg, err := reg.FetchPackage(context.Background(), "old")
	if err != nil || pkg.Description != "Old" {
		t.Fatalf("FetchPackage = %+v, %v", pkg, err)
	}
	versions, err := reg.FetchVersions(context.Background(), "old")
	if err != nil || len(versions) != 2 || versions[0].Number != "1.1" || versions[0].Status != core.StatusDeprecated {
		t.Errorf("FetchVersions = %+v, %v", versions, err)
	}
}
