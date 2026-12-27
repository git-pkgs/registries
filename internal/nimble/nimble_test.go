package nimble

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/git-pkgs/registries/internal/core"
)

// newFixtureServer stands in for the catalog and for the git servers in it.
func newFixtureServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var catalogRequests atomic.Int32
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/packages.json":
			catalogRequests.Add(1)
			data := readFixture(t, "packages.json")
			_, _ = w.Write([]byte(strings.ReplaceAll(string(data), "https://github.com", server.URL)))
		case "/guzba/mummy/info/refs", "/dom96/jester/info/refs", "/dup/twotags/info/refs":
			if r.URL.Query().Get("service") != "git-upload-pack" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
			_, _ = w.Write(readFixture(t, path.Base(path.Dir(path.Dir(r.URL.Path)))+".refs"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server, &catalogRequests
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestFetchPackage(t *testing.T) {
	server, _ := newFixtureServer(t)
	reg := New(server.URL, core.DefaultClient())

	pkg, err := reg.FetchPackage(context.Background(), "mummy")
	if err != nil {
		t.Fatalf("FetchPackage failed: %v", err)
	}
	if pkg.Name != "mummy" || pkg.Description != "Multithreaded HTTP + WebSocket server" || pkg.Licenses != "MIT" {
		t.Errorf("FetchPackage(mummy) = %+v", pkg)
	}
	if pkg.Homepage != server.URL+"/guzba/mummy" {
		t.Errorf("Homepage = %q", pkg.Homepage)
	}
	if !slices.Equal(pkg.Keywords, []string{"web", "http", "server", "websockets"}) {
		t.Errorf("Keywords = %v", pkg.Keywords)
	}
	if pkg.Metadata["method"] != "git" {
		t.Errorf("method = %v", pkg.Metadata["method"])
	}
	if _, ok := pkg.Metadata["alias"]; ok {
		t.Errorf("a package that is not an alias has alias metadata: %v", pkg.Metadata["alias"])
	}
}

func TestFetchPackageFollowsAlias(t *testing.T) {
	server, _ := newFixtureServer(t)
	reg := New(server.URL, core.DefaultClient())

	// nimantic_versioning is an alias entry with no url, renamed to nimver.
	pkg, err := reg.FetchPackage(context.Background(), "nimantic_versioning")
	if err != nil {
		t.Fatalf("FetchPackage failed: %v", err)
	}
	if pkg.Name != "nimver" || pkg.Metadata["alias"] != "nimantic_versioning" {
		t.Errorf("Name = %q, alias = %v, want nimver reached through nimantic_versioning", pkg.Name, pkg.Metadata["alias"])
	}
	if !strings.HasSuffix(pkg.Repository, "/vinpogo/nimver") {
		t.Errorf("Repository = %q", pkg.Repository)
	}
}

func TestPackageNamesIgnoreCaseAndUnderscores(t *testing.T) {
	server, _ := newFixtureServer(t)
	reg := New(server.URL, core.DefaultClient())

	for _, name := range []string{"sha256_64B", "SHA25664b", "Sha256_64b"} {
		pkg, err := reg.FetchPackage(context.Background(), name)
		if err != nil {
			t.Errorf("FetchPackage(%q) failed: %v", name, err)
			continue
		}
		if pkg.Name != "sha256_64B" {
			t.Errorf("FetchPackage(%q).Name = %q, want the name the catalog lists", name, pkg.Name)
		}
	}
}

func TestFetchVersions(t *testing.T) {
	server, _ := newFixtureServer(t)
	reg := New(server.URL, core.DefaultClient())

	// jester has annotated tags, which the advertisement lists twice, and a
	// v before each version.
	versions, err := reg.FetchVersions(context.Background(), "jester")
	if err != nil {
		t.Fatalf("FetchVersions failed: %v", err)
	}
	var got, tags []string
	for _, v := range versions {
		got = append(got, v.Number)
		tags = append(tags, v.Metadata["tag"].(string))
		if v.Licenses != "MIT" {
			t.Errorf("version %s has license %q", v.Number, v.Licenses)
		}
	}
	want := []string{"0.6.0", "0.5.0", "0.4.3", "0.4.2", "0.4.1", "0.4.0", "0.3.0", "0.2.1", "0.2.0", "0.1.1", "0.1.0"}
	if !slices.Equal(got, want) {
		t.Errorf("jester versions = %v, want %v", got, want)
	}
	if tags[0] != "v0.6.0" || tags[len(tags)-1] != "v0.1.0" {
		t.Errorf("jester tags = %v", tags)
	}

	// mummy has two digit patch versions, which sort after the single digit ones.
	versions, err = reg.FetchVersions(context.Background(), "mummy")
	if err != nil {
		t.Fatalf("FetchVersions failed: %v", err)
	}
	if len(versions) != 37 || versions[0].Number != "0.4.8" || versions[9].Number != "0.3.8" || versions[18].Number != "0.2.17" || versions[25].Number != "0.2.10" || versions[26].Number != "0.2.9" {
		var numbers []string
		for _, v := range versions {
			numbers = append(numbers, v.Number)
		}
		t.Errorf("mummy versions = %v", numbers)
	}
}

func TestFetchVersionsWithSubdirQuery(t *testing.T) {
	server, _ := newFixtureServer(t)
	reg := New(server.URL, core.DefaultClient())

	for _, name := range []string{"mummy_query_subdir", "mummy_key_subdir"} {
		versions, err := reg.FetchVersions(context.Background(), name)
		if err != nil || len(versions) != 37 {
			t.Errorf("FetchVersions(%s) = %d versions, %v, want 37", name, len(versions), err)
		}
		pkg, err := reg.FetchPackage(context.Background(), name)
		if err != nil || pkg.Metadata["subdir"] != "examples" || !strings.HasSuffix(pkg.Repository, "/guzba/mummy") || !strings.HasSuffix(pkg.Homepage, "/guzba/mummy") {
			t.Errorf("FetchPackage(%s) = %+v, %v, want subdir examples and no query in the repository or homepage", name, pkg, err)
		}
	}
}

func TestFetchVersionsKeepsOneTagPerVersion(t *testing.T) {
	server, _ := newFixtureServer(t)
	reg := New(server.URL, core.DefaultClient())

	versions, err := reg.FetchVersions(context.Background(), "twotags")
	var numbers []string
	for _, v := range versions {
		numbers = append(numbers, v.Number)
	}
	if want := []string{"1.0", "1.0.0", "0.9.0"}; err != nil || !slices.Equal(numbers, want) {
		t.Errorf("FetchVersions(twotags) = %v, %v, want %v once each", numbers, err, want)
	}
}

func TestFetchVersionsOfMercurialPackage(t *testing.T) {
	server, _ := newFixtureServer(t)
	reg := New(server.URL, core.DefaultClient())

	versions, err := reg.FetchVersions(context.Background(), "linagl")
	if !errors.Is(err, errors.ErrUnsupported) || versions != nil {
		t.Errorf("FetchVersions(linagl) = %v, %v, want an unsupported error", versions, err)
	}
}

func TestFetchVersionsWhenRepositoryIsGone(t *testing.T) {
	server, _ := newFixtureServer(t)
	reg := New(server.URL, core.DefaultClient())

	// nimver is in the catalog, but its repository answers 404 on the test
	// server. The package exists, so that is not a missing package.
	_, err := reg.FetchVersions(context.Background(), "nimver")
	var notFound *core.NotFoundError
	if err == nil || errors.As(err, &notFound) {
		t.Errorf("FetchVersions(nimver) error = %v, want an error that is not NotFoundError", err)
	}
}

func TestFetchVersionsRejectsOtherReplies(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/packages.json" {
			_, _ = w.Write([]byte(`[{"name":"pkg","url":"` + "http://" + r.Host + `/o/pkg","method":"git"}]`))
			return
		}
		_, _ = w.Write([]byte("<html>Bad gateway</html>"))
	}))
	defer server.Close()

	reg := New(server.URL, core.DefaultClient())
	if versions, err := reg.FetchVersions(context.Background(), "pkg"); err == nil {
		t.Errorf("FetchVersions = %v, want an error for a reply that is not a ref advertisement", versions)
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
}

func TestAliasProblems(t *testing.T) {
	tests := map[string]struct {
		catalog  string
		notFound bool
	}{
		"alias loop":           {`[{"name":"a","alias":"b"},{"name":"b","alias":"a"}]`, false},
		"alias of itself":      {`[{"name":"a","alias":"A"}]`, false},
		"alias target missing": {`[{"name":"a","alias":"gone"}]`, true},
		"two step alias":       {`[{"name":"a","alias":"b"},{"name":"b","alias":"c"},{"name":"c","url":"https://github.com/o/c","method":"git"}]`, false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tt.catalog))
			}))
			defer server.Close()

			pkg, err := New(server.URL, core.DefaultClient()).FetchPackage(context.Background(), "a")
			if name == "two step alias" {
				if err != nil || pkg.Name != "c" {
					t.Errorf("FetchPackage = %+v, %v, want c", pkg, err)
				}
				return
			}
			var notFound *core.NotFoundError
			if err == nil || errors.As(err, &notFound) != tt.notFound {
				t.Errorf("FetchPackage = %+v, %v, want an error (not found: %v)", pkg, err, tt.notFound)
			}
		})
	}
}

func TestCatalogIsFetchedOnce(t *testing.T) {
	server, catalogRequests := newFixtureServer(t)
	reg := New(server.URL, core.DefaultClient())

	for _, name := range []string{"mummy", "jester", "nimantic_versioning"} {
		if _, err := reg.FetchPackage(context.Background(), name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := reg.FetchVersions(context.Background(), "mummy"); err != nil {
		t.Fatal(err)
	}
	if got := catalogRequests.Load(); got != 1 {
		t.Errorf("catalog fetched %d times, want 1", got)
	}
}

func TestDefaultRegistryReadsOfficialCatalog(t *testing.T) {
	if got := New("", nil).catalogURL; got != DefaultCatalogURL {
		t.Errorf("catalog URL = %q, want %q", got, DefaultCatalogURL)
	}
	if got := New("https://mirror.example/", nil).catalogURL; got != "https://mirror.example/packages.json" {
		t.Errorf("catalog URL of a mirror = %q", got)
	}
	// The links still point at the directory, not at the catalog host.
	if got := New("", nil).URLs().Registry("mummy", ""); got != "https://nimble.directory/pkg/mummy" {
		t.Errorf("Registry URL = %q", got)
	}
}

func TestFetchDependenciesIsUnsupported(t *testing.T) {
	server, _ := newFixtureServer(t)
	reg := New(server.URL, core.DefaultClient())

	deps, err := reg.FetchDependencies(context.Background(), "mummy", "0.4.8")
	if !errors.Is(err, errors.ErrUnsupported) || deps != nil {
		t.Errorf("FetchDependencies = %v, %v, want an unsupported error and not an empty list", deps, err)
	}
}

func TestFetchMaintainers(t *testing.T) {
	server, _ := newFixtureServer(t)
	reg := New(server.URL, core.DefaultClient())

	maintainers, err := reg.FetchMaintainers(context.Background(), "mummy")
	if err != nil {
		t.Fatalf("FetchMaintainers failed: %v", err)
	}
	if len(maintainers) != 0 {
		t.Errorf("expected no maintainers, got %d", len(maintainers))
	}
}

func TestURLBuilder(t *testing.T) {
	reg := New("https://nimble.directory", nil)
	urls := reg.URLs()

	tests := []struct {
		name     string
		fn       func() string
		expected string
	}{
		{"registry", func() string { return urls.Registry("chronicles", "0.10.3") }, "https://nimble.directory/pkg/chronicles/0.10.3"},
		{"registry_no_version", func() string { return urls.Registry("chronicles", "") }, "https://nimble.directory/pkg/chronicles"},
		{"purl", func() string { return urls.PURL("chronicles", "0.10.3") }, "pkg:nimble/chronicles@0.10.3"},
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
	if reg.Ecosystem() != "nimble" {
		t.Errorf("expected ecosystem 'nimble', got %q", reg.Ecosystem())
	}
}
