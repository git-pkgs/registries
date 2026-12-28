//go:build !tinygo

package fetch

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/git-pkgs/registries"
	_ "github.com/git-pkgs/registries/internal/vagrant"
	"github.com/git-pkgs/registries/safehttp"
)

func TestResolveVagrant(t *testing.T) {
	const catalog = `{"name": "acme/base", "versions": [
		{"version": "1.0", "providers": [{"name": "virtualbox", "url": "{{base}}/1.0.box", "architecture": "amd64"}]},
		{"version": "0.9", "providers": [{"name": "virtualbox", "url": "{{base}}/0.9.box"}]},
		{"version": "2.0", "providers": [{"name": "virtualbox", "url": "{{base}}/a.box"}, {"name": "libvirt", "url": "{{base}}/b.box"}]}]}`
	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/base.json":
			_, _ = w.Write([]byte(strings.ReplaceAll(catalog, "{{base}}", server.URL)))
		case "/1.0.box":
			http.Redirect(w, r, "/storage/1.0", http.StatusFound)
		case "/storage/1.0":
			_, _ = w.Write([]byte("box"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := registries.DefaultClient()
	client.HTTPClient = server.Client()
	reg, err := registries.New("vagrant", server.URL+"/base.json", client)
	if err != nil {
		t.Fatal(err)
	}
	r := NewResolver(WithAddressPolicy(safehttp.Options{AllowLoopback: true}))
	r.RegisterRegistry(reg)

	for _, tt := range []struct {
		version, arch, path string
		want                error
	}{
		{"1.0", "", "/1.0.box", nil},
		{"1.0", "amd64", "/1.0.box", nil},
		{"1.0", "arm64", "", ErrNoMatchingArtifact},
		{"0.9", "", "/0.9.box", nil},
		{"0.9", "amd64", "", ErrNoMatchingArtifact}, // as in Vagrant, unknown is not a match
		{"2.0", "", "", ErrNoDownloadURL},           // two providers
		{"3.0", "", "", ErrNotFound},
	} {
		info, err := r.ResolveWithOptions(context.Background(), "vagrant", "acme/base", tt.version,
			ResolveOptions{Qualifiers: map[string]string{"arch": tt.arch}})
		if !errors.Is(err, tt.want) {
			t.Errorf("%+v: err = %v", tt, err)
		} else if tt.want == nil && info.URL != server.URL+tt.path {
			t.Errorf("%+v: URL = %q", tt, info.URL)
		}
	}

	// Vagrant Cloud redirects box downloads to its storage.
	fetcher := NewFetcher(WithHTTPClient(server.Client()), WithAllowPrivateHosts("127.0.0.1"))
	defer func() { _ = fetcher.Close() }()
	artifact, err := fetcher.Fetch(context.Background(), server.URL+"/1.0.box")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = artifact.Body.Close() }()
	if body, err := io.ReadAll(artifact.Body); err != nil || string(body) != "box" {
		t.Errorf("body = %q, %v", body, err)
	}
}
