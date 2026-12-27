//go:build !tinygo

package fetch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/git-pkgs/registries"
	_ "github.com/git-pkgs/registries/internal/apk"
	"github.com/git-pkgs/registries/safehttp"
)

func TestResolveAPKv3(t *testing.T) {
	index, err := os.ReadFile("../internal/apk/testdata/x86_64.adb")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/main/x86_64/Packages.adb" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(index)
	}))
	defer server.Close()

	client := registries.DefaultClient()
	client.HTTPClient = server.Client()

	for _, tt := range []struct {
		path, name, version, arch string
		want                      error
	}{
		{"/main/x86_64", "tool", "1.2.3-r10", "x86_64", nil},
		{"/main/x86_64", "tool-doc", "1.2.3-r10", "x86_64", nil}, // noarch
		{"/main/x86_64", "tool", "1.2.3-r10", "aarch64", ErrNoMatchingArtifact},
		{"/main/x86_64/Packages.adb", "tool", "1.2.3-r10", "", nil},
		{"/main/x86_64/Packages.adb", "tool", "9.9.9-r0", "", ErrNotFound},
	} {
		reg, err := registries.New("apk", server.URL+tt.path, client)
		if err != nil {
			t.Fatal(err)
		}
		r := NewResolver(WithAddressPolicy(safehttp.Options{AllowLoopback: true}))
		r.RegisterRegistry(reg)
		info, err := r.ResolveWithOptions(context.Background(), "apk", "alpine/"+tt.name, tt.version,
			ResolveOptions{Qualifiers: map[string]string{"arch": tt.arch}})
		if !errors.Is(err, tt.want) {
			t.Errorf("%+v: err = %v", tt, err)
			continue
		}
		if want := server.URL + "/main/x86_64/" + tt.name + "-" + tt.version + ".apk"; tt.want == nil && info.URL != want {
			t.Errorf("%+v: URL = %q, want %q", tt, info.URL, want)
		}
	}
}
