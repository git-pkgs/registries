package cocoapods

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
	"time"

	"github.com/git-pkgs/registries/internal/core"
)

// newFixtureServer stands in for trunk.cocoapods.org. The files in testdata
// were recorded from it and from the CocoaPods/Specs repository: the response
// for the pod Alamofire (with the versions cut down to four) and the podspecs
// of Alamofire 5.12.2 and AlamofireImage 4.4.0. Like Trunk, the server answers
// a request for a podspec with a redirect to the file, and Alamofire 5.12.2 is
// the latest version although "5.9.1" is the last in the sorted list.
func newFixtureServer(t *testing.T) *httptest.Server {
	t.Helper()
	files := map[string]string{
		"/api/v1/pods/Alamofire":                                  "Alamofire.pod.json",
		"/Specs/Alamofire/5.12.2/Alamofire.podspec.json":          "Alamofire-5.12.2.podspec.json",
		"/Specs/AlamofireImage/4.4.0/AlamofireImage.podspec.json": "AlamofireImage-4.4.0.podspec.json",
	}
	redirects := map[string]string{
		"/api/v1/pods/Alamofire/specs/latest":     "/Specs/Alamofire/5.12.2/Alamofire.podspec.json",
		"/api/v1/pods/Alamofire/specs/5.12.2":     "/Specs/Alamofire/5.12.2/Alamofire.podspec.json",
		"/api/v1/pods/AlamofireImage/specs/4.4.0": "/Specs/AlamofireImage/4.4.0/AlamofireImage.podspec.json",
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if target, ok := redirects[r.URL.Path]; ok {
			http.Redirect(w, r, target, http.StatusSeeOther)
			return
		}
		file, ok := files[r.URL.Path]
		if !ok {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"Not found"}`))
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

	pkg, err := reg.FetchPackage(context.Background(), "Alamofire")
	if err != nil {
		t.Fatalf("FetchPackage failed: %v", err)
	}
	// The metadata is in the podspec. The list of versions of the pod has none.
	if pkg.Name != "Alamofire" || pkg.Description != "Elegant HTTP Networking in Swift" {
		t.Errorf("FetchPackage = %+v", pkg)
	}
	if pkg.Homepage != "https://github.com/Alamofire/Alamofire" || pkg.Repository != "https://github.com/Alamofire/Alamofire" {
		t.Errorf("Homepage = %q, Repository = %q", pkg.Homepage, pkg.Repository)
	}
	if pkg.Licenses != "MIT" {
		t.Errorf("Licenses = %q", pkg.Licenses)
	}
	if pkg.LatestVersion != "5.12.2" {
		t.Errorf("LatestVersion = %q, want 5.12.2 and not the last of the sorted list", pkg.LatestVersion)
	}
}

func TestFetchPackageUsesDescriptionWithoutSummary(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"name":"P","version":"1.0","description":"Long text","license":{"type":"MIT"}}`))
	}))
	defer server.Close()

	pkg, err := New(server.URL, core.DefaultClient()).FetchPackage(context.Background(), "P")
	if err != nil || pkg.Description != "Long text" || pkg.Licenses != "MIT" {
		t.Errorf("FetchPackage = %+v, %v", pkg, err)
	}
}

func TestFetchVersions(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	versions, err := reg.FetchVersions(context.Background(), "Alamofire")
	if err != nil {
		t.Fatalf("FetchVersions failed: %v", err)
	}
	var numbers []string
	for _, v := range versions {
		numbers = append(numbers, v.Number)
	}
	if want := []string{"1.1.3", "1.1.4", "5.9.0", "5.9.1"}; !slices.Equal(numbers, want) {
		t.Errorf("versions = %v, want %v", numbers, want)
	}
	// Trunk writes dates as "2015-01-09 22:10:57 UTC"
	if want := time.Date(2015, 1, 9, 22, 10, 57, 0, time.UTC); !versions[0].PublishedAt.Equal(want) {
		t.Errorf("PublishedAt = %v, want %v", versions[0].PublishedAt, want)
	}
	if want := time.Date(2024, 3, 31, 1, 24, 57, 0, time.UTC); !versions[3].PublishedAt.Equal(want) {
		t.Errorf("PublishedAt = %v, want %v", versions[3].PublishedAt, want)
	}
}

func TestTrunkTime(t *testing.T) {
	tests := []struct {
		name string
		json string
		want time.Time
	}{
		{"trunk", `"2015-01-09 22:10:57 UTC"`, time.Date(2015, 1, 9, 22, 10, 57, 0, time.UTC)},
		{"rfc3339", `"2021-03-04T05:06:07Z"`, time.Date(2021, 3, 4, 5, 6, 7, 0, time.UTC)},
		{"unknown form", `"last Tuesday"`, time.Time{}},
		{"null", `null`, time.Time{}},
		{"number", `12`, time.Time{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got trunkTime
			if err := got.UnmarshalJSON([]byte(tt.json)); err != nil {
				t.Fatalf("UnmarshalJSON(%s) failed: %v", tt.json, err)
			}
			if !time.Time(got).Equal(tt.want) {
				t.Errorf("UnmarshalJSON(%s) = %v, want %v", tt.json, time.Time(got), tt.want)
			}
		})
	}
}

func TestFetchVersionsWithAnUnreadableDate(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"versions":[{"name":"1.0","created_at":"soon"},{"name":"2.0","created_at":"2015-01-09 22:10:57 UTC"}]}`))
	}))
	defer server.Close()

	versions, err := New(server.URL, core.DefaultClient()).FetchVersions(context.Background(), "P")
	if err != nil || len(versions) != 2 {
		t.Fatalf("FetchVersions = %+v, %v", versions, err)
	}
	if !versions[0].PublishedAt.IsZero() || versions[1].PublishedAt.IsZero() {
		t.Errorf("PublishedAt = %v, %v", versions[0].PublishedAt, versions[1].PublishedAt)
	}
}

func TestFetchDependencies(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	deps, err := reg.FetchDependencies(context.Background(), "AlamofireImage", "4.4.0")
	if err != nil {
		t.Fatalf("FetchDependencies failed: %v", err)
	}
	if len(deps) != 1 || deps[0].Name != "Alamofire" || deps[0].Requirements != "~> 5.11" || deps[0].Scope != core.Runtime {
		t.Errorf("deps = %+v", deps)
	}

	deps, err = reg.FetchDependencies(context.Background(), "Alamofire", "5.12.2")
	if err != nil || len(deps) != 0 {
		t.Errorf("Alamofire deps = %+v, %v, want none", deps, err)
	}
}

func TestFetchDependenciesSortedAndFormatted(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"name":"P","version":"1.0","dependencies":{"Zed":[],"Beta":["~> 1.0",">= 1.2"],"Alpha":"2.0"}}`))
	}))
	defer server.Close()

	deps, err := New(server.URL, core.DefaultClient()).FetchDependencies(context.Background(), "P", "1.0")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range deps {
		got = append(got, d.Name+"="+d.Requirements)
	}
	if want := "Alpha=2.0|Beta=~> 1.0, >= 1.2|Zed="; strings.Join(got, "|") != want {
		t.Errorf("deps = %q, want %q", strings.Join(got, "|"), want)
	}
}

func TestNotFound(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	var notFound *core.NotFoundError
	if _, err := reg.FetchPackage(context.Background(), "nonexistent"); !errors.As(err, &notFound) || notFound.Version != "" {
		t.Errorf("FetchPackage err = %v, want NotFoundError for the package, not for a version", err)
	}
	if _, err := reg.FetchVersions(context.Background(), "nonexistent"); !errors.As(err, &notFound) {
		t.Errorf("FetchVersions err = %v, want NotFoundError", err)
	}
	if _, err := reg.FetchMaintainers(context.Background(), "nonexistent"); !errors.As(err, &notFound) {
		t.Errorf("FetchMaintainers err = %v, want NotFoundError", err)
	}
	_, err := reg.FetchDependencies(context.Background(), "Alamofire", "9.9.9")
	if !errors.As(err, &notFound) || notFound.Version != "9.9.9" {
		t.Errorf("FetchDependencies err = %v, want NotFoundError for the version", err)
	}
}

func TestFetchMaintainers(t *testing.T) {
	reg := New(newFixtureServer(t).URL, core.DefaultClient())

	maintainers, err := reg.FetchMaintainers(context.Background(), "Alamofire")
	if err != nil {
		t.Fatalf("FetchMaintainers failed: %v", err)
	}
	if len(maintainers) != 3 || maintainers[0].Name != "Christian Noon" || maintainers[0].Email == "" {
		t.Errorf("maintainers = %+v", maintainers)
	}
}

func TestURLBuilder(t *testing.T) {
	reg := New("https://trunk.cocoapods.org", nil)
	urls := reg.URLs()

	tests := []struct {
		name     string
		fn       func() string
		expected string
	}{
		{"registry", func() string { return urls.Registry("Alamofire", "5.8.0") }, "https://cocoapods.org/pods/Alamofire"},
		{"documentation", func() string { return urls.Documentation("Alamofire", "5.8.0") }, "https://cocoadocs.org/docsets/Alamofire/5.8.0/"},
		{"purl", func() string { return urls.PURL("Alamofire", "5.8.0") }, "pkg:cocoapods/Alamofire@5.8.0"},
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
	if reg.Ecosystem() != "cocoapods" {
		t.Errorf("expected ecosystem 'cocoapods', got %q", reg.Ecosystem())
	}
}
