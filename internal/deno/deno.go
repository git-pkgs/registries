// Package deno provides a registry client for Deno modules.
package deno

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/git-pkgs/registries/internal/core"
	"github.com/git-pkgs/registries/internal/urlparser"
)

const (
	DefaultURL = "https://cdn.deno.land"
	ecosystem  = "deno"
)

func init() {
	core.Register(ecosystem, DefaultURL, func(baseURL string, client *core.Client) core.Registry {
		return New(baseURL, client)
	})
}

type Registry struct {
	baseURL string
	client  *core.Client
	urls    *URLs
}

func New(baseURL string, client *core.Client) *Registry {
	if baseURL == "" {
		baseURL = DefaultURL
	}
	r := &Registry{
		baseURL: strings.TrimSuffix(baseURL, "/"),
		client:  client,
	}
	r.urls = &URLs{baseURL: r.baseURL}
	return r
}

func (r *Registry) Ecosystem() string {
	return ecosystem
}

func (r *Registry) URLs() core.URLBuilder { //nolint:ireturn
	return r.urls
}

// versionsResponse is /{name}/meta/versions.json on the CDN.
type versionsResponse struct {
	Latest   string   `json:"latest"`
	Versions []string `json:"versions"`
}

// versionMetaResponse is /{name}/versions/{version}/meta/meta.json. It also
// lists every file of the release, which is not read here.
type versionMetaResponse struct {
	UploadedAt    string        `json:"uploaded_at"`
	UploadOptions uploadOptions `json:"upload_options"`
}

type uploadOptions struct {
	Type       string `json:"type"`
	Repository string `json:"repository"`
	Ref        string `json:"ref"`
}

// getJSON reads a file from the CDN. A missing file is reported as a missing
// module, and any other failure, such as a lookup error, is passed on as it is.
func (r *Registry) getJSON(ctx context.Context, path, name, version string, out any) error {
	if err := r.client.GetJSON(ctx, r.baseURL+path, out); err != nil {
		if httpErr, ok := err.(*core.HTTPError); ok && httpErr.IsNotFound() {
			return &core.NotFoundError{Ecosystem: ecosystem, Name: name, Version: version}
		}
		return err
	}
	return nil
}

func (r *Registry) fetchVersions(ctx context.Context, name string) (*versionsResponse, error) {
	var resp versionsResponse
	path := fmt.Sprintf("/%s/meta/versions.json", url.PathEscape(name))
	if err := r.getJSON(ctx, path, name, "", &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// FetchPackage reads the versions and then the metadata of the latest release,
// which names the repository. The CDN has no description for a module.
func (r *Registry) FetchPackage(ctx context.Context, name string) (*core.Package, error) {
	resp, err := r.fetchVersions(ctx, name)
	if err != nil {
		return nil, err
	}

	pkg := &core.Package{
		Name:          name,
		Homepage:      fmt.Sprintf("https://deno.land/x/%s", name),
		LatestVersion: resp.Latest,
	}
	if resp.Latest == "" {
		return pkg, nil
	}

	var meta versionMetaResponse
	path := fmt.Sprintf("/%s/versions/%s/meta/meta.json", url.PathEscape(name), url.PathEscape(resp.Latest))
	if err := r.getJSON(ctx, path, name, resp.Latest, &meta); err != nil {
		var notFound *core.NotFoundError
		if !errors.As(err, &notFound) {
			return nil, err
		}
		return pkg, nil
	}

	if meta.UploadOptions.Type == "github" && meta.UploadOptions.Repository != "" {
		pkg.Repository = urlparser.Parse("https://github.com/" + meta.UploadOptions.Repository)
	}
	pkg.Metadata = map[string]any{"upload_type": meta.UploadOptions.Type}
	return pkg, nil
}

func (r *Registry) FetchVersions(ctx context.Context, name string) ([]core.Version, error) {
	resp, err := r.fetchVersions(ctx, name)
	if err != nil {
		return nil, err
	}

	versions := make([]core.Version, 0, len(resp.Versions))
	for _, v := range resp.Versions {
		versions = append(versions, core.Version{
			Number: v,
		})
	}

	return versions, nil
}

func (r *Registry) FetchDependencies(ctx context.Context, name, version string) ([]core.Dependency, error) {
	// Deno modules use URL imports, not a manifest file
	// Dependencies are determined by analyzing the source code
	// The API doesn't expose a dependency list directly
	return nil, nil
}

func (r *Registry) FetchMaintainers(ctx context.Context, name string) ([]core.Maintainer, error) {
	// Deno modules are linked to GitHub repos
	// Maintainer info would come from the GitHub API
	return nil, nil
}

type URLs struct {
	baseURL string
}

func (u *URLs) Registry(name, version string) string {
	if version != "" {
		return fmt.Sprintf("https://deno.land/x/%s@%s", name, version)
	}
	return fmt.Sprintf("https://deno.land/x/%s", name)
}

func (u *URLs) Download(name, version string) string {
	if version == "" {
		return ""
	}
	return fmt.Sprintf("https://deno.land/x/%s@%s/mod.ts", name, version)
}

func (u *URLs) Documentation(name, version string) string {
	if version != "" {
		return fmt.Sprintf("https://deno.land/x/%s@%s", name, version)
	}
	return fmt.Sprintf("https://deno.land/x/%s", name)
}

func (u *URLs) PURL(name, version string) string {
	if version != "" {
		return fmt.Sprintf("pkg:deno/%s@%s", name, version)
	}
	return fmt.Sprintf("pkg:deno/%s", name)
}
