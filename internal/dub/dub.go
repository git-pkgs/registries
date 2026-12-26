// Package dub provides a registry client for D language packages.
package dub

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/git-pkgs/registries/internal/core"
	"github.com/git-pkgs/registries/internal/urlparser"
	"github.com/git-pkgs/vers"
)

const (
	DefaultURL = "https://code.dlang.org"
	ecosystem  = "dub"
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

// infoResponse is what /api/packages/{name}/info returns. The description,
// homepage and license belong to each version, and the repository is an object.
type infoResponse struct {
	Name             string        `json:"name"`
	Owner            string        `json:"owner"`
	DocumentationURL string        `json:"documentationURL"`
	Categories       []string      `json:"categories"`
	Repository       repository    `json:"repository"`
	Versions         []versionInfo `json:"versions"`
}

type repository struct {
	Kind    string `json:"kind"`
	Owner   string `json:"owner"`
	Project string `json:"project"`
}

type versionInfo struct {
	Version      string                 `json:"version"`
	Date         string                 `json:"date"`
	License      string                 `json:"license"`
	Description  string                 `json:"description"`
	Homepage     string                 `json:"homepage"`
	Dependencies map[string]interface{} `json:"dependencies"`
}

// forgeHosts maps the repository kinds of the registry to their host.
var forgeHosts = map[string]string{
	"github":    "github.com",
	"gitlab":    "gitlab.com",
	"bitbucket": "bitbucket.org",
	"forgejo":   "codeberg.org",
}

// url returns the web address of the repository, or nothing for a kind that is
// not known.
func (r repository) url() string {
	host, ok := forgeHosts[r.Kind]
	if !ok || r.Owner == "" || r.Project == "" {
		return ""
	}
	return "https://" + host + "/" + r.Owner + "/" + r.Project
}

// fetchInfo downloads the package with all of its versions.
func (r *Registry) fetchInfo(ctx context.Context, name, version string) (*infoResponse, error) {
	url := fmt.Sprintf("%s/api/packages/%s/info", r.baseURL, name)

	var resp infoResponse
	if err := r.client.GetJSON(ctx, url, &resp); err != nil {
		if httpErr, ok := err.(*core.HTTPError); ok && httpErr.IsNotFound() {
			return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name, Version: version}
		}
		return nil, err
	}
	return &resp, nil
}

// isBranch reports whether a version names a branch, such as ~master.
func isBranch(version string) bool {
	return strings.HasPrefix(version, "~")
}

// latest returns the newest release, which is the one that describes the
// package. Branches are only used when there is no release.
func (resp *infoResponse) latest() *versionInfo {
	var best *versionInfo
	for i := range resp.Versions {
		v := &resp.Versions[i]
		if isBranch(v.Version) {
			continue
		}
		if best == nil || vers.Compare(v.Version, best.Version) > 0 {
			best = v
		}
	}
	if best == nil && len(resp.Versions) > 0 {
		best = &resp.Versions[len(resp.Versions)-1]
	}
	return best
}

func (r *Registry) FetchPackage(ctx context.Context, name string) (*core.Package, error) {
	resp, err := r.fetchInfo(ctx, name, "")
	if err != nil {
		return nil, err
	}

	pkg := &core.Package{
		Name:     resp.Name,
		Keywords: resp.Categories,
		Metadata: map[string]any{
			"owner":             resp.Owner,
			"documentation_url": resp.DocumentationURL,
		},
	}
	latest := resp.latest()
	if latest != nil {
		pkg.Description = latest.Description
		pkg.Homepage = latest.Homepage
		pkg.Licenses = latest.License
		pkg.LatestVersion = latest.Version
	}

	// The repository of the registry, or else a repository homepage
	pkg.Repository = resp.Repository.url()
	if pkg.Repository == "" {
		pkg.Repository = urlparser.CanonicalURL(pkg.Homepage)
	}
	return pkg, nil
}

func (r *Registry) FetchVersions(ctx context.Context, name string) ([]core.Version, error) {
	resp, err := r.fetchInfo(ctx, name, "")
	if err != nil {
		return nil, err
	}

	versions := make([]core.Version, 0, len(resp.Versions))
	for _, v := range resp.Versions {
		var publishedAt time.Time
		if v.Date != "" {
			// Try parsing ISO format
			publishedAt, _ = time.Parse(time.RFC3339, v.Date)
			if publishedAt.IsZero() {
				publishedAt, _ = time.Parse("2006-01-02T15:04:05", v.Date)
			}
		}

		versions = append(versions, core.Version{
			Number:      v.Version,
			PublishedAt: publishedAt,
			Licenses:    v.License,
		})
	}

	return versions, nil
}

func (r *Registry) FetchDependencies(ctx context.Context, name, version string) ([]core.Dependency, error) {
	resp, err := r.fetchInfo(ctx, name, version)
	if err != nil {
		return nil, err
	}

	// Find the matching version
	var targetVersion *versionInfo
	for i := range resp.Versions {
		if resp.Versions[i].Version == version {
			targetVersion = &resp.Versions[i]
			break
		}
	}

	if targetVersion == nil {
		return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name, Version: version}
	}

	var deps []core.Dependency
	for depName, constraint := range targetVersion.Dependencies {
		var requirements string
		var optional bool
		switch c := constraint.(type) {
		case string:
			requirements = c
		case map[string]interface{}:
			// Complex dependency with version field
			if v, ok := c["version"].(string); ok {
				requirements = v
			}
			optional, _ = c["optional"].(bool)
		}

		deps = append(deps, core.Dependency{
			Name:         depName,
			Requirements: requirements,
			Scope:        core.Runtime,
			Optional:     optional,
		})
	}

	// Sort for consistent output
	sort.Slice(deps, func(i, j int) bool {
		return deps[i].Name < deps[j].Name
	})

	return deps, nil
}

func (r *Registry) FetchMaintainers(ctx context.Context, name string) ([]core.Maintainer, error) {
	resp, err := r.fetchInfo(ctx, name, "")
	if err != nil {
		return nil, err
	}

	if resp.Owner == "" {
		return nil, nil
	}

	return []core.Maintainer{{
		Login: resp.Owner,
	}}, nil
}

type URLs struct {
	baseURL string
}

func (u *URLs) Registry(name, version string) string {
	if version != "" {
		return fmt.Sprintf("%s/packages/%s/%s", u.baseURL, name, version)
	}
	return fmt.Sprintf("%s/packages/%s", u.baseURL, name)
}

func (u *URLs) Download(name, version string) string {
	if version == "" {
		return ""
	}
	return fmt.Sprintf("%s/packages/%s/%s.zip", u.baseURL, name, version)
}

func (u *URLs) Documentation(name, version string) string {
	if version != "" {
		return fmt.Sprintf("%s/packages/%s/%s", u.baseURL, name, version)
	}
	return fmt.Sprintf("%s/packages/%s", u.baseURL, name)
}

func (u *URLs) PURL(name, version string) string {
	if version != "" {
		return fmt.Sprintf("pkg:dub/%s@%s", name, version)
	}
	return fmt.Sprintf("pkg:dub/%s", name)
}
