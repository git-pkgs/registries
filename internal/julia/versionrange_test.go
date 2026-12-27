package julia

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

// registryServer serves the Deps.toml files of JSON and DataFrames as they are
// in the General registry. The test data was recorded from there.
func registryServer(t *testing.T) *httptest.Server {
	t.Helper()
	files := map[string]string{
		"/J/JSON/Deps.toml":       "JSON.Deps.toml",
		"/D/DataFrames/Deps.toml": "DataFrames.Deps.toml",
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

func depNames(deps []core.Dependency) []string {
	names := make([]string, len(deps))
	for i, d := range deps {
		names[i] = d.Name
	}
	return names
}

func TestFetchDependenciesCombinesSectionsOfRanges(t *testing.T) {
	reg := New(registryServer(t).URL, core.DefaultClient())

	tests := []struct {
		name, version string
		want          []string
	}{
		// [1] has Logging, PrecompileTools, StructUtils and UUIDs, ["0 - 1"] Dates and
		// Unicode, and ["0.21 - 1"] Parsers
		{"JSON", "1.14.0", []string{"Dates", "Logging", "Parsers", "PrecompileTools", "StructUtils", "UUIDs", "Unicode"}},
		// [0], ["0 - 0.20.0"] and ["0 - 1"], and not ["0.21 - 1"]
		{"JSON", "0.20.0", []string{"Dates", "Distributed", "Mmap", "Sockets", "Test", "Unicode"}},
		{"JSON", "0.21.0", []string{"Dates", "Mmap", "Parsers", "Unicode"}},
		// REPL stops at "1.6" and PrecompileTools starts at "1.6", and the versions
		// after 1.6.0 have them both
		{"DataFrames", "1.8.3", []string{
			"Compat", "DataAPI", "DataStructures", "Future", "InlineStrings", "InvertedIndices",
			"IteratorInterfaceExtensions", "LinearAlgebra", "Markdown", "Missings", "PooledArrays",
			"PrecompileTools", "PrettyTables", "Printf", "Random", "Reexport", "SentinelArrays",
			"SortingAlgorithms", "Statistics", "TableTraits", "Tables", "Unicode",
		}},
		// "1.4 - 1.5" has 1.5.0 and "0.18 - 1.6" has it too
		{"DataFrames", "1.5.0", []string{
			"Compat", "DataAPI", "Future", "InlineStrings", "InvertedIndices",
			"IteratorInterfaceExtensions", "LinearAlgebra", "Markdown", "Missings", "PooledArrays",
			"PrettyTables", "Printf", "REPL", "Random", "Reexport", "SentinelArrays",
			"SnoopPrecompile", "SortingAlgorithms", "Statistics", "TableTraits", "Tables", "Unicode",
		}},
		// "0.19.1 - 1" starts after 0.19.0
		{"DataFrames", "0.19.0", []string{
			"CategoricalArrays", "Compat", "InvertedIndices", "IteratorInterfaceExtensions", "Missings",
			"PooledArrays", "Printf", "REPL", "Reexport", "SortingAlgorithms",
			"Statistics", "StatsBase", "TableTraits", "Tables", "Unicode",
		}},
		{"DataFrames", "0.19.1", []string{
			"CategoricalArrays", "Compat", "DataAPI", "InvertedIndices", "IteratorInterfaceExtensions", "Missings",
			"PooledArrays", "Printf", "REPL", "Reexport", "SortingAlgorithms",
			"Statistics", "TableTraits", "Tables", "Unicode",
		}},
	}

	for _, tt := range tests {
		deps, err := reg.FetchDependencies(context.Background(), tt.name, tt.version)
		if err != nil {
			t.Errorf("%s %s: %v", tt.name, tt.version, err)
			continue
		}
		if got := depNames(deps); !slices.Equal(got, tt.want) {
			t.Errorf("%s %s = %v, want %v", tt.name, tt.version, got, tt.want)
		}
		for _, d := range deps {
			if d.Scope != core.Runtime {
				t.Errorf("%s %s: %s has scope %q", tt.name, tt.version, d.Name, d.Scope)
			}
		}
	}
}

func TestFetchDependenciesOutsideEveryRange(t *testing.T) {
	reg := New(registryServer(t).URL, core.DefaultClient())

	// The sections of JSON end at 1, so a later major version has nothing
	deps, err := reg.FetchDependencies(context.Background(), "JSON", "2.0.0")
	if err != nil || len(deps) != 0 {
		t.Errorf("JSON 2.0.0 = %v, %v, want none", depNames(deps), err)
	}
}

func TestFetchDependenciesListsEachOnce(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("[1]\nB = \"b\"\nA = \"a\"\n[\"1.2 - 1\"]\nA = \"a\"\nC = \"c\"\n\n# a comment\n[\"2\"]\nD = \"d\"\n"))
	}))
	defer server.Close()

	deps, err := New(server.URL, core.DefaultClient()).FetchDependencies(context.Background(), "X", "1.2.0")
	if got := depNames(deps); err != nil || !slices.Equal(got, []string{"A", "B", "C"}) {
		t.Errorf("dependencies = %v, %v", got, err)
	}
}

func TestFetchDependenciesRejectsWhatItCannotRead(t *testing.T) {
	for _, content := range []string{"[\"x\"]\nA = \"a\"\n", "[\"1 - 2 - 3\"]\nA = \"a\"\n", "[\"1.2.3.4\"]\n", "[\"1 -\"]\n"} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(content))
		}))
		_, err := New(server.URL, core.DefaultClient()).FetchDependencies(context.Background(), "X", "1.0.0")
		var notFound *core.NotFoundError
		if err == nil || errors.As(err, &notFound) {
			t.Errorf("Deps.toml %q: err = %v, want a failure to read it", content, err)
		}
		server.Close()
	}

	reg := New(registryServer(t).URL, core.DefaultClient())
	if _, err := reg.FetchDependencies(context.Background(), "JSON", "one"); err == nil {
		t.Error("a version that is not one gave no error")
	}
}

func TestVersionRangeContains(t *testing.T) {
	tests := []struct {
		header  string
		in, out []string
	}{
		{"1", []string{"1.0.0", "1.14.0", "1.99.9"}, []string{"0.9.9", "2.0.0"}},
		{"0", []string{"0.0.1", "0.21.4"}, []string{"1.0.0"}},
		{"1.2", []string{"1.2.0", "1.2.9"}, []string{"1.1.9", "1.3.0"}},
		{"1.2.3", []string{"1.2.3"}, []string{"1.2.2", "1.2.4"}},
		{"0 - 0.20.0", []string{"0.0.0", "0.19.5", "0.20.0"}, []string{"0.20.1", "0.21.0", "1.0.0"}},
		{"0.21 - 1", []string{"0.21.0", "0.30.0", "1.14.0", "1.99.0"}, []string{"0.20.9", "2.0.0"}},
		{"1.4 - 1.5", []string{"1.4.0", "1.5.0", "1.5.9"}, []string{"1.3.9", "1.6.0"}},
		{"0.19.1 - 1", []string{"0.19.1", "0.20.0"}, []string{"0.19.0"}},
		{"1 - 1.5.0", []string{"1.0.0", "1.5.0"}, []string{"1.5.1", "1.6.0"}},
		{"1.2 - 1.2.0", []string{"1.2.0"}, []string{"1.2.1"}},
		{"1.2.0 - 1.2", []string{"1.2.0", "1.2.7"}, []string{"1.3.0", "1.1.9"}},
		{"v1.2 - v1.3", []string{"1.2.0", "1.3.4"}, []string{"1.4.0"}},
		{"*", []string{"0.0.0", "7.8.9"}, nil},
		{"2 - 1", nil, []string{"1.0.0", "1.5.0", "2.0.0", "3.0.0"}},
	}
	for _, tt := range tests {
		r, err := parseVersionRange(tt.header)
		if err != nil {
			t.Errorf("parseVersionRange(%q): %v", tt.header, err)
			continue
		}
		for _, v := range tt.in {
			n, _ := parseVersion(v)
			if !r.contains(n) {
				t.Errorf("%q does not contain %s", tt.header, v)
			}
		}
		for _, v := range tt.out {
			n, _ := parseVersion(v)
			if r.contains(n) {
				t.Errorf("%q contains %s", tt.header, v)
			}
		}
	}
}

func TestParseVersion(t *testing.T) {
	tests := map[string][versionParts]uint64{
		"1.14.0":      {1, 14, 0},
		"v1.2.3":      {1, 2, 3},
		"1.2":         {1, 2, 0},
		"1":           {1, 0, 0},
		"1.0.0-DEV":   {1, 0, 0},
		"1.2.3-rc1+4": {1, 2, 3},
		"0.7.0+build": {0, 7, 0},
	}
	for s, want := range tests {
		if got, err := parseVersion(s); err != nil || got != want {
			t.Errorf("parseVersion(%q) = %v, %v, want %v", s, got, err, want)
		}
	}
	for _, s := range []string{"", "x", "1.2.3.4", "1..2", "-1", "1.x", "99999999999999999999"} {
		if _, err := parseVersion(s); err == nil {
			t.Errorf("parseVersion(%q) gave no error", s)
		}
	}
}

func TestParseVersionRangeRejects(t *testing.T) {
	for _, s := range []string{"", "x", "1.2.3.4", "1 - 2 - 3", "1 -", "- 1", "1 - x", "1 - 1.2.3.4", "-"} {
		if _, err := parseVersionRange(s); err == nil {
			t.Errorf("parseVersionRange(%q) gave no error", s)
		}
	}
}

func TestParseDepsTomlKeepsTheOrderAndSections(t *testing.T) {
	sections, err := parseDepsToml("Orphan = \"o\"\n[1]\nA = \"a\"\n  B  =  \"b\"\nnot a dependency\n[\"0 - 0\"]\n")
	if err != nil || len(sections) != 2 {
		t.Fatalf("sections = %+v, %v", sections, err)
	}
	if !slices.Equal(sections[0].deps, []string{"A", "B"}) || len(sections[1].deps) != 0 {
		t.Errorf("deps = %v and %v", sections[0].deps, sections[1].deps)
	}
	if strings.Contains(strings.Join(sections[0].deps, ","), "Orphan") {
		t.Error("a dependency before any header was taken")
	}
}
