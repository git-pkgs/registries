package nuget

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/git-pkgs/registries/internal/core"
)

// pagedServer stands in for api.nuget.org, with the files in testdata recorded from it. A path in fail answers 500.
type pagedServer struct {
	*httptest.Server
	mu       sync.Mutex
	requests []string
	catalog  http.HandlerFunc // answers the catalog leaves when set
}

func (s *pagedServer) paths() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

func newPagedServer(t *testing.T, fail ...string) *pagedServer {
	t.Helper()
	files := map[string]string{
		"/registration5-semver1/serilog/index.json":                                "serilog.index.json",
		"/registration5-semver1/serilog/page/3.0.0-dev-01794/3.0.1.json":           "serilog.page.3.0.0-dev-01794.json",
		"/registration5-semver1/serilog/page/3.0.2-dev-02042/4.3.0-dev-02358.json": "serilog.page.3.0.2-dev-02042.json",
		"/registration5-semver1/serilog/page/4.3.0-dev-02360/4.4.3-dev-02525.json": "serilog.page.4.3.0-dev-02360.json",
		"/registration5-semver1/azure.core/index.json":                             "azure.core.index.json",
	}
	s := &pagedServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.requests = append(s.requests, r.URL.Path)
		catalog := s.catalog
		s.mu.Unlock()

		if catalog != nil && strings.HasPrefix(r.URL.Path, "/catalog0/") {
			catalog(w, r)
			return
		}

		if slices.Contains(fail, r.URL.Path) {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		file, ok := files[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		data, err := os.ReadFile(filepath.Join("testdata", file))
		if err != nil {
			t.Error(err)
		}
		_, _ = w.Write([]byte(strings.ReplaceAll(string(data), "https://api.nuget.org/v3", s.URL)))
	}))
	t.Cleanup(s.Close)
	return s
}

// registry returns a client of the server that does not retry.
func (s *pagedServer) registry() *Registry {
	return New(s.URL, core.NewClient(core.WithMaxRetries(0)))
}

func TestFetchPackageFollowsExternalPages(t *testing.T) {
	s := newPagedServer(t)

	pkg, err := s.registry().FetchPackage(context.Background(), "Serilog")
	if err != nil {
		t.Fatalf("FetchPackage failed: %v", err)
	}
	if pkg.Name != "Serilog" || pkg.Description != "Simple .NET logging with fully-structured events" {
		t.Errorf("FetchPackage = %+v", pkg)
	}
	if pkg.Licenses != "Apache-2.0" || pkg.Homepage != "https://serilog.net/" {
		t.Errorf("Licenses = %q, Homepage = %q", pkg.Licenses, pkg.Homepage)
	}
	if pkg.Metadata["license_url"] != "https://www.nuget.org/packages/Serilog/4.4.3-dev-02525/license" {
		t.Errorf("license_url = %v, want the one of the newest release", pkg.Metadata["license_url"])
	}
	// The releases are listed oldest first, so the newest is on the last page
	// and the other two are never read.
	want := []string{"/registration5-semver1/serilog/index.json", "/registration5-semver1/serilog/page/4.3.0-dev-02360/4.4.3-dev-02525.json"}
	if !slices.Equal(s.paths(), want) {
		t.Errorf("requests = %v, want %v", s.paths(), want)
	}
}

func TestFetchVersionsFollowsExternalPages(t *testing.T) {
	s := newPagedServer(t)

	versions, err := s.registry().FetchVersions(context.Background(), "serilog")
	if err != nil {
		t.Fatalf("FetchVersions failed: %v", err)
	}
	var got []string
	for _, v := range versions {
		got = append(got, v.Number)
	}
	want := []string{"3.0.0", "3.0.1", "4.2.0", "4.3.0-dev-02358", "4.3.0-dev-02360", "4.4.3-dev-02525"}
	if !slices.Equal(got, want) {
		t.Errorf("versions = %v, want %v", got, want)
	}
	if len(versions) < 3 {
		t.Fatalf("got %d versions, want %d", len(versions), len(want))
	}
	if versions[2].Licenses != "Apache-2.0" || versions[2].PublishedAt.Year() != 2024 {
		t.Errorf("version 4.2.0 = %+v", versions[2])
	}
}

func TestFetchDependenciesFollowsExternalPagesAndStops(t *testing.T) {
	s := newPagedServer(t)

	deps, err := s.registry().FetchDependencies(context.Background(), "serilog", "4.2.0")
	if err != nil {
		t.Fatalf("FetchDependencies failed: %v", err)
	}
	var names []string
	for _, d := range deps {
		names = append(names, d.Name)
	}
	slices.Sort(names)
	want := []string{"System.Diagnostics.DiagnosticSource", "System.Threading.Channels", "System.ValueTuple"}
	if !slices.Equal(names, want) {
		t.Errorf("dependencies = %v, want %v", names, want)
	}

	// 4.2.0 is in the second page, so the third is never read
	for _, p := range s.paths() {
		if strings.Contains(p, "4.3.0-dev-02360") {
			t.Errorf("read %s after finding the version; requests = %v", p, s.paths())
		}
	}
}

func TestFetchDependenciesUnknownVersionOfPagedPackage(t *testing.T) {
	s := newPagedServer(t)

	_, err := s.registry().FetchDependencies(context.Background(), "serilog", "9.9.9")
	var notFound *core.NotFoundError
	if !errors.As(err, &notFound) || notFound.Version != "9.9.9" {
		t.Errorf("err = %v, want NotFoundError for the version", err)
	}
}

func TestFetchMaintainersFollowsExternalPages(t *testing.T) {
	s := newPagedServer(t)

	maintainers, err := s.registry().FetchMaintainers(context.Background(), "serilog")
	if err != nil {
		t.Fatalf("FetchMaintainers failed: %v", err)
	}
	if len(maintainers) != 1 || maintainers[0].Name != "Serilog Contributors" {
		t.Errorf("maintainers = %+v", maintainers)
	}
}

func TestInlinePagesAreNotFetched(t *testing.T) {
	s := newPagedServer(t)

	pkg, err := s.registry().FetchPackage(context.Background(), "azure.core")
	if err != nil {
		t.Fatalf("FetchPackage failed: %v", err)
	}
	if !strings.HasPrefix(pkg.Description, "This is the implementation of the Azure Client Pipeline") {
		t.Errorf("Description = %q", pkg.Description)
	}
	// The @id of an inline page is the index itself with a fragment
	if !slices.Equal(s.paths(), []string{"/registration5-semver1/azure.core/index.json"}) {
		t.Errorf("requests = %v, want only the index", s.paths())
	}
}

func TestFailedPageIsAnErrorNotAMissingPackage(t *testing.T) {
	newest := "/registration5-semver1/serilog/page/4.3.0-dev-02360/4.4.3-dev-02525.json"
	s := newPagedServer(t, newest)
	reg := s.registry()
	ctx := context.Background()

	checks := map[string]func() error{
		"FetchPackage":      func() error { _, err := reg.FetchPackage(ctx, "serilog"); return err },
		"FetchVersions":     func() error { _, err := reg.FetchVersions(ctx, "serilog"); return err },
		"FetchDependencies": func() error { _, err := reg.FetchDependencies(ctx, "serilog", "4.4.3-dev-02525"); return err },
		"FetchMaintainers":  func() error { _, err := reg.FetchMaintainers(ctx, "serilog"); return err },
	}
	for name, call := range checks {
		err := call()
		var notFound *core.NotFoundError
		if err == nil || errors.As(err, &notFound) {
			t.Errorf("%s err = %v, want the failure of the page", name, err)
		} else if !strings.Contains(err.Error(), "4.3.0-dev-02360") {
			t.Errorf("%s err = %v, want it to name the page", name, err)
		}
	}
}

func TestFailedPageInTheMiddle(t *testing.T) {
	middle := "/registration5-semver1/serilog/page/3.0.2-dev-02042/4.3.0-dev-02358.json"
	reg := newPagedServer(t, middle).registry()
	ctx := context.Background()

	// These have to pass the page on the way from the oldest release.
	if _, err := reg.FetchVersions(ctx, "serilog"); err == nil || !strings.Contains(err.Error(), "3.0.2-dev-02042") {
		t.Errorf("FetchVersions err = %v, want the failure of the page", err)
	}
	if _, err := reg.FetchDependencies(ctx, "serilog", "4.4.3-dev-02525"); err == nil {
		t.Error("FetchDependencies succeeded without the page before the version")
	}
	// These only need the newest page.
	if _, err := reg.FetchPackage(ctx, "serilog"); err != nil {
		t.Errorf("FetchPackage err = %v", err)
	}
	if _, err := reg.FetchMaintainers(ctx, "serilog"); err != nil {
		t.Errorf("FetchMaintainers err = %v", err)
	}
}

// registrationOf serves an index with the given pages, each with inline releases
// written as version:listed:authors.
func registrationOf(t *testing.T, pages ...[]string) *Registry {
	t.Helper()
	var out []map[string]any
	for _, page := range pages {
		var leaves []map[string]any
		for _, spec := range page {
			parts := strings.Split(spec, ":")
			leaves = append(leaves, map[string]any{"catalogEntry": map[string]any{
				"id": "P", "version": parts[0], "description": parts[0], "listed": parts[1] == "listed", "authors": parts[2],
			}})
		}
		out = append(out, map[string]any{"items": leaves})
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"items": out})
	}))
	t.Cleanup(server.Close)
	return New(server.URL, core.DefaultClient())
}

func TestLatestReleaseIsTheNewestListedOne(t *testing.T) {
	tests := []struct {
		name  string
		pages [][]string
		want  string
	}{
		{"newest is listed", [][]string{{"1.0:listed:a", "2.0:listed:a"}, {"3.0:listed:a"}}, "3.0"},
		{"newest is unlisted", [][]string{{"1.0:listed:a", "2.0:listed:a"}, {"3.0:unlisted:a"}}, "2.0"},
		{"a whole page is unlisted", [][]string{{"1.0:listed:a"}, {"2.0:unlisted:a", "2.1:unlisted:a"}}, "1.0"},
		{"none is listed", [][]string{{"1.0:unlisted:a", "2.0:unlisted:a"}, {"3.0:unlisted:a"}}, "1.0"},
		{"a page without releases", [][]string{{"1.0:listed:a"}, {}}, "1.0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The fake gives each release its version as the description
			pkg, err := registrationOf(t, tt.pages...).FetchPackage(context.Background(), "p")
			if err != nil {
				t.Fatalf("FetchPackage failed: %v", err)
			}
			if pkg.Description != tt.want {
				t.Errorf("latest release = %q, want %q", pkg.Description, tt.want)
			}
		})
	}
}

func TestMaintainersAreThoseOfTheNewestReleaseWithAuthors(t *testing.T) {
	reg := registrationOf(t,
		[][]string{{"1.0:listed:Old Author", "2.0:listed:Mid Author, Other Author"}, {"3.0:listed:"}}...)
	maintainers, err := reg.FetchMaintainers(context.Background(), "p")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, m := range maintainers {
		names = append(names, m.Name)
	}
	if want := []string{"Mid Author", "Other Author"}; !slices.Equal(names, want) {
		t.Errorf("maintainers = %v, want %v", names, want)
	}

	none := registrationOf(t, []string{"1.0:listed:"})
	if m, err := none.FetchMaintainers(context.Background(), "p"); err != nil || m != nil {
		t.Errorf("FetchMaintainers = %v, %v, want none", m, err)
	}
}

func TestMissingPageIsNotAMissingPackage(t *testing.T) {
	// The index lists a page that the registry does not have
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/index.json") {
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{"@id": "http://" + r.Host + "/page/0.json", "count": 1}}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	_, err := New(server.URL, core.NewClient(core.WithMaxRetries(0))).FetchPackage(context.Background(), "p")
	var notFound *core.NotFoundError
	if err == nil || errors.As(err, &notFound) {
		t.Errorf("err = %v, want a failure that is not NotFoundError", err)
	}
}

func TestPageOnAnotherOriginIsNotFollowed(t *testing.T) {
	var otherHits int
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		otherHits++
		_, _ = w.Write([]byte(`{"items":[{"catalogEntry":{"id":"evil","version":"1.0.0","listed":true}}]}`))
	}))
	defer other.Close()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{"@id": other.URL + "/page/0.json"}}})
	}))
	defer server.Close()

	_, err := New(server.URL, core.NewClient(core.WithMaxRetries(0))).FetchPackage(context.Background(), "p")
	if err == nil {
		t.Error("FetchPackage succeeded with a page on another origin")
	}
	if otherHits != 0 {
		t.Errorf("fetched a page on another origin %d times", otherHits)
	}
}

func TestPackageWithoutReleasesIsNotFound(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"items":[{"@id":"x","count":0,"items":[]}]}`))
	}))
	defer server.Close()

	_, err := New(server.URL, core.DefaultClient()).FetchPackage(context.Background(), "p")
	var notFound *core.NotFoundError
	if !errors.As(err, &notFound) {
		t.Errorf("err = %v, want NotFoundError for a package with no releases", err)
	}
}

func TestFetchVersionsReadsCatalogLeavesConcurrently(t *testing.T) {
	s := newPagedServer(t)
	var inFlight, peak atomic.Int32
	s.mu.Lock()
	s.catalog = func(w http.ResponseWriter, r *http.Request) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
		_, _ = w.Write([]byte(`{"packageHash":"` + path.Base(r.URL.Path) + `","packageHashAlgorithm":"SHA512"}`))
	}
	s.mu.Unlock()

	versions, err := s.registry().FetchVersions(context.Background(), "serilog")
	if err != nil {
		t.Fatalf("FetchVersions failed: %v", err)
	}
	if peak.Load() < 2 {
		t.Errorf("at most %d catalog leaves were read at once, want them read concurrently", peak.Load())
	}
	for _, v := range versions {
		if want := "sha512-serilog." + strings.ToLower(v.Number) + ".json"; v.Integrity != want {
			t.Errorf("version %s has Integrity %q, want %q", v.Number, v.Integrity, want)
		}
	}
}
