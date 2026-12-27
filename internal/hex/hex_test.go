package hex

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/git-pkgs/registries/internal/core"
)

func TestFetchPackage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/packages/phoenix" {
			t.Errorf("unexpected path: %s", r.URL.Path)
			w.WriteHeader(404)
			return
		}

		resp := packageResponse{
			Name: "phoenix",
			Meta: metaInfo{
				Description: "Peace of mind from prototype to production",
				Licenses:    []string{"MIT"},
				Links: map[string]string{
					"GitHub":  "https://github.com/phoenixframework/phoenix",
					"Website": "https://www.phoenixframework.org",
				},
			},
			Downloads: downloadsInfo{All: 50000000},
			Owners: []ownerInfo{
				{Username: "chrismccord", Email: "chris@example.com"},
			},
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	reg := New(server.URL, core.DefaultClient())
	pkg, err := reg.FetchPackage(context.Background(), "phoenix")
	if err != nil {
		t.Fatalf("FetchPackage failed: %v", err)
	}

	if pkg.Name != "phoenix" {
		t.Errorf("expected name 'phoenix', got %q", pkg.Name)
	}
	if pkg.Repository != "https://github.com/phoenixframework/phoenix" {
		t.Errorf("unexpected repository: %q", pkg.Repository)
	}
	if pkg.Licenses != "MIT" {
		t.Errorf("unexpected licenses: %q", pkg.Licenses)
	}
}

func TestFetchPackageDoesNotUseNonForgeHomepageAsRepository(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := packageResponse{
			Name: "example",
			Meta: metaInfo{
				Links: map[string]string{
					"Website": "https://example.com/packages/example",
				},
			},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	reg := New(server.URL, core.DefaultClient())
	pkg, err := reg.FetchPackage(context.Background(), "example")
	if err != nil {
		t.Fatalf("FetchPackage failed: %v", err)
	}

	if pkg.Repository != "" {
		t.Errorf("expected no repository, got %q", pkg.Repository)
	}
}

func TestFetchPackageUsesExplicitSelfHostedRepositoryLink(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := packageResponse{
			Name: "example",
			Meta: metaInfo{
				Links: map[string]string{
					"Repository": "https://git.example.com/example/example",
				},
			},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	reg := New(server.URL, core.DefaultClient())
	pkg, err := reg.FetchPackage(context.Background(), "example")
	if err != nil {
		t.Fatalf("FetchPackage failed: %v", err)
	}

	if pkg.Repository != "https://git.example.com/example/example" {
		t.Errorf("unexpected repository: %q", pkg.Repository)
	}
}

func TestFetchDependencies(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/packages/phoenix/releases/1.7.0" {
			w.WriteHeader(404)
			return
		}

		resp := versionResponse{
			Version: "1.7.0",
			Requirements: map[string]requirementInfo{
				"plug":           {Requirement: "~> 1.14", Optional: false},
				"phoenix_pubsub": {Requirement: "~> 2.1", Optional: false},
				"telemetry":      {Requirement: "~> 0.4 or ~> 1.0", Optional: true},
			},
		}

		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	reg := New(server.URL, core.DefaultClient())
	deps, err := reg.FetchDependencies(context.Background(), "phoenix", "1.7.0")
	if err != nil {
		t.Fatalf("FetchDependencies failed: %v", err)
	}

	if len(deps) != 3 {
		t.Fatalf("expected 3 dependencies, got %d", len(deps))
	}

	optionalCount := 0
	for _, d := range deps {
		if d.Optional {
			optionalCount++
		}
	}

	if optionalCount != 1 {
		t.Errorf("expected 1 optional dep, got %d", optionalCount)
	}
}

func TestFetchMaintainers(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := packageResponse{
			Name: "phoenix",
			Owners: []ownerInfo{
				{Username: "chrismccord", Email: "chris@example.com"},
				{Username: "josevalim", Email: "jose@example.com"},
			},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	reg := New(server.URL, core.DefaultClient())
	maintainers, err := reg.FetchMaintainers(context.Background(), "phoenix")
	if err != nil {
		t.Fatalf("FetchMaintainers failed: %v", err)
	}

	if len(maintainers) != 2 {
		t.Fatalf("expected 2 maintainers, got %d", len(maintainers))
	}

	if maintainers[0].Login != "chrismccord" {
		t.Errorf("expected login 'chrismccord', got %q", maintainers[0].Login)
	}
}

func TestURLBuilder(t *testing.T) {
	reg := New("https://hex.pm", nil)
	urls := reg.URLs()

	tests := []struct {
		name     string
		fn       func() string
		expected string
	}{
		{"registry", func() string { return urls.Registry("phoenix", "1.7.0") }, "https://hex.pm/packages/phoenix/1.7.0"},
		{"download", func() string { return urls.Download("phoenix", "1.7.0") }, "https://repo.hex.pm/tarballs/phoenix-1.7.0.tar"},
		{"documentation", func() string { return urls.Documentation("phoenix", "1.7.0") }, "https://hexdocs.pm/phoenix/1.7.0"},
		{"purl", func() string { return urls.PURL("phoenix", "1.7.0") }, "pkg:hex/phoenix@1.7.0"},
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
	if reg.Ecosystem() != "hex" {
		t.Errorf("expected ecosystem 'hex', got %q", reg.Ecosystem())
	}
}
