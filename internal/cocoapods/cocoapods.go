// Package cocoapods provides a registry client for CocoaPods (iOS/macOS).
package cocoapods

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/git-pkgs/registries/internal/core"
)

const (
	DefaultURL = "https://trunk.cocoapods.org"
	ecosystem  = "cocoapods"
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

// podResponse is /api/v1/pods/{name}. The versions have a name and a date and
// nothing else. The podspec of a version is a separate request.
type podResponse struct {
	Name     string        `json:"name"`
	Versions []versionInfo `json:"versions"`
	Owners   []ownerInfo   `json:"owners"`
}

type versionInfo struct {
	Name      string    `json:"name"`
	CreatedAt trunkTime `json:"created_at"`
}

// trunkTime reads the timestamps of Trunk, such as "2015-01-09 22:10:57 UTC",
// and also RFC 3339. A date in any other form is left empty rather than failing
// the whole response.
type trunkTime time.Time

func (t *trunkTime) UnmarshalJSON(data []byte) error {
	var text string
	if err := json.Unmarshal(data, &text); err != nil {
		return nil //nolint:nilerr // not a string, so no date
	}
	for _, layout := range []string{"2006-01-02 15:04:05 MST", time.RFC3339} {
		if parsed, err := time.Parse(layout, text); err == nil {
			*t = trunkTime(parsed)
			return nil
		}
	}
	return nil
}

type podSpec struct {
	Name          string                 `json:"name"`
	Version       string                 `json:"version"`
	Summary       string                 `json:"summary"`
	Description   string                 `json:"description"`
	Homepage      string                 `json:"homepage"`
	License       interface{}            `json:"license"`
	Authors       interface{}            `json:"authors"`
	Source        map[string]interface{} `json:"source"`
	Dependencies  map[string]interface{} `json:"dependencies"`
	Platforms     map[string]string      `json:"platforms"`
	SwiftVersions interface{}            `json:"swift_versions"`
}

type ownerInfo struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

// fetchPod downloads the list of versions and the owners of a pod.
func (r *Registry) fetchPod(ctx context.Context, name, version string) (*podResponse, error) {
	url := fmt.Sprintf("%s/api/v1/pods/%s", r.baseURL, url.PathEscape(name))

	var resp podResponse
	if err := r.client.GetJSON(ctx, url, &resp); err != nil {
		if httpErr, ok := err.(*core.HTTPError); ok && httpErr.IsNotFound() {
			return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name, Version: version}
		}
		return nil, err
	}
	return &resp, nil
}

// fetchSpec downloads the podspec of a version, or of the latest version when
// version is "latest". Trunk answers with a redirect to the podspec in the
// CocoaPods/Specs repository.
func (r *Registry) fetchSpec(ctx context.Context, name, version string) (*podSpec, error) {
	url := fmt.Sprintf("%s/api/v1/pods/%s/specs/%s", r.baseURL, url.PathEscape(name), url.PathEscape(version))

	var spec podSpec
	if err := r.client.GetJSON(ctx, url, &spec); err != nil {
		if httpErr, ok := err.(*core.HTTPError); ok && httpErr.IsNotFound() {
			if version == latestSpec {
				version = ""
			}
			return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name, Version: version}
		}
		return nil, err
	}
	return &spec, nil
}

// latestSpec asks Trunk for the newest version. Its list of versions is sorted
// as text, so the last entry of it is not the newest.
const latestSpec = "latest"

func (r *Registry) FetchPackage(ctx context.Context, name string) (*core.Package, error) {
	spec, err := r.fetchSpec(ctx, name, latestSpec)
	if err != nil {
		return nil, err
	}

	pkg := &core.Package{
		Name:          name,
		Description:   spec.Summary,
		Homepage:      spec.Homepage,
		Repository:    core.ExtractRepoURL(spec.Source),
		Licenses:      core.ExtractLicense(spec.License),
		LatestVersion: spec.Version,
	}
	if pkg.Description == "" {
		pkg.Description = spec.Description
	}
	return pkg, nil
}

func (r *Registry) FetchVersions(ctx context.Context, name string) ([]core.Version, error) {
	resp, err := r.fetchPod(ctx, name, "")
	if err != nil {
		return nil, err
	}

	versions := make([]core.Version, len(resp.Versions))
	for i, v := range resp.Versions {
		versions[i] = core.Version{
			Number:      v.Name,
			PublishedAt: time.Time(v.CreatedAt),
		}
	}

	return versions, nil
}

func (r *Registry) FetchDependencies(ctx context.Context, name, version string) ([]core.Dependency, error) {
	spec, err := r.fetchSpec(ctx, name, version)
	if err != nil {
		return nil, err
	}

	var deps []core.Dependency
	for depName, req := range spec.Dependencies {
		deps = append(deps, core.Dependency{
			Name:         depName,
			Requirements: formatRequirement(req),
			Scope:        core.Runtime,
		})
	}
	sort.Slice(deps, func(i, j int) bool { return deps[i].Name < deps[j].Name })

	return deps, nil
}

func formatRequirement(req interface{}) string {
	switch v := req.(type) {
	case string:
		return v
	case []interface{}:
		parts := make([]string, len(v))
		for i, p := range v {
			if s, ok := p.(string); ok {
				parts[i] = s
			}
		}
		return strings.Join(parts, ", ")
	}
	return ""
}

func (r *Registry) FetchMaintainers(ctx context.Context, name string) ([]core.Maintainer, error) {
	resp, err := r.fetchPod(ctx, name, "")
	if err != nil {
		return nil, err
	}

	maintainers := make([]core.Maintainer, len(resp.Owners))
	for i, owner := range resp.Owners {
		maintainers[i] = core.Maintainer{
			Name:  owner.Name,
			Email: owner.Email,
		}
	}

	return maintainers, nil
}

type URLs struct {
	baseURL string
}

func (u *URLs) Registry(name, version string) string {
	if version != "" {
		return fmt.Sprintf("https://cocoapods.org/pods/%s", name)
	}
	return fmt.Sprintf("https://cocoapods.org/pods/%s", name)
}

func (u *URLs) Download(name, version string) string {
	// CocoaPods doesn't have direct download URLs; packages are fetched via git/http sources
	return ""
}

func (u *URLs) Documentation(name, version string) string {
	if version != "" {
		return fmt.Sprintf("https://cocoadocs.org/docsets/%s/%s/", name, version)
	}
	return fmt.Sprintf("https://cocoadocs.org/docsets/%s/", name)
}

func (u *URLs) PURL(name, version string) string {
	if version != "" {
		return fmt.Sprintf("pkg:cocoapods/%s@%s", name, version)
	}
	return fmt.Sprintf("pkg:cocoapods/%s", name)
}
