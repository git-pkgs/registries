// Package cpan provides a registry client for CPAN/MetaCPAN (Perl).
package cpan

import (
	"context"
	"errors"
	"fmt"
	neturl "net/url"
	"strings"
	"time"

	"github.com/git-pkgs/registries/internal/core"
	"github.com/git-pkgs/registries/internal/urlparser"
)

const (
	DefaultURL = "https://fastapi.metacpan.org"
	ecosystem  = "cpan"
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

// distributionResponse is a release as MetaCPAN describes it. For a release
// the name is that of the release, such as Moose-2.4001. The module endpoint
// describes a file of it instead, with a name such as Moose.pm.
type distributionResponse struct {
	Name         string   `json:"name"`
	Distribution string   `json:"distribution"`
	Abstract     string   `json:"abstract"`
	Version      string   `json:"version"`
	License      []string `json:"license"`
	Author       string   `json:"author"`
	Resources    struct {
		Homepage   string `json:"homepage"`
		Repository struct {
			URL  string `json:"url"`
			Web  string `json:"web"`
			Type string `json:"type"`
		} `json:"repository"`
		Bugtracker struct {
			Web string `json:"web"`
		} `json:"bugtracker"`
	} `json:"resources"`
	Dependency []dependencyInfo `json:"dependency"`
	Date       string           `json:"date"`
}

type dependencyInfo struct {
	Module       string `json:"module"`
	Version      string `json:"version"`
	Phase        string `json:"phase"`
	Relationship string `json:"relationship"`
}

type releaseSearchResponse struct {
	Hits struct {
		Hits []struct {
			Source releaseInfo `json:"_source"`
		} `json:"hits"`
	} `json:"hits"`
}

type releaseInfo struct {
	Name         string   `json:"name"`
	Version      string   `json:"version"`
	Distribution string   `json:"distribution"`
	Date         string   `json:"date"`
	License      []string `json:"license"`
	Status       string   `json:"status"`
	Checksum     string   `json:"checksum_sha256"`

	Dependency []dependencyInfo `json:"dependency"`
}

type authorResponse struct {
	Name    string   `json:"name"`
	Email   []string `json:"email"`
	PAUSEID string   `json:"pauseid"`
	Website []string `json:"website"`
}

// distributionName turns a module name into the name of its distribution, which
// is how CPAN identifies a package: Moose::Role is written Moose-Role.
func distributionName(name string) string {
	return strings.ReplaceAll(name, "::", "-")
}

// fetchLatest downloads the newest release of a distribution. A name written
// as a module, such as LWP::UserAgent, that is not the name of a distribution is
// looked up as a module to find the distribution that has it, libwww-perl.
func (r *Registry) fetchLatest(ctx context.Context, name string) (*distributionResponse, error) {
	resp, err := r.fetchRelease(ctx, name, distributionName(name))
	var notFound *core.NotFoundError
	if !errors.As(err, &notFound) || !strings.Contains(name, "::") {
		return resp, err
	}

	var module struct {
		Distribution string `json:"distribution"`
	}
	endpoint := fmt.Sprintf("%s/v1/module/%s", r.baseURL, neturl.PathEscape(name))
	if err := r.client.GetJSON(ctx, endpoint, &module); err != nil {
		if httpErr, ok := err.(*core.HTTPError); ok && httpErr.IsNotFound() {
			return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name}
		}
		return nil, err
	}
	if module.Distribution == "" {
		return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name}
	}
	return r.fetchRelease(ctx, name, module.Distribution)
}

func (r *Registry) fetchRelease(ctx context.Context, name, distribution string) (*distributionResponse, error) {
	endpoint := fmt.Sprintf("%s/v1/release/%s", r.baseURL, neturl.PathEscape(distribution))

	var resp distributionResponse
	if err := r.client.GetJSON(ctx, endpoint, &resp); err != nil {
		if httpErr, ok := err.(*core.HTTPError); ok && httpErr.IsNotFound() {
			return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name}
		}
		return nil, err
	}
	return &resp, nil
}

func (r *Registry) FetchPackage(ctx context.Context, name string) (*core.Package, error) {
	resp, err := r.fetchLatest(ctx, name)
	if err != nil {
		return nil, err
	}

	var repository string
	if resp.Resources.Repository.Web != "" {
		repository = urlparser.Parse(resp.Resources.Repository.Web)
	}
	if repository == "" && resp.Resources.Repository.URL != "" {
		repository = urlparser.Parse(resp.Resources.Repository.URL)
	}

	var licenses string
	if len(resp.License) > 0 {
		licenses = strings.Join(resp.License, ",")
	}

	pkgName := resp.Distribution
	if pkgName == "" {
		pkgName = distributionName(name)
	}

	return &core.Package{
		Name:          pkgName,
		Description:   resp.Abstract,
		Homepage:      resp.Resources.Homepage,
		Repository:    repository,
		Licenses:      licenses,
		LatestVersion: resp.Version,
		Metadata: map[string]any{
			"author":     resp.Author,
			"bugtracker": resp.Resources.Bugtracker.Web,
		},
	}, nil
}

func (r *Registry) FetchVersions(ctx context.Context, name string) ([]core.Version, error) {
	// Use the release endpoint to search for all versions
	distName := strings.ReplaceAll(name, "::", "-")
	url := fmt.Sprintf("%s/v1/release/_search?q=distribution:%s&size=100&sort=date:desc", r.baseURL, distName)

	var resp releaseSearchResponse
	if err := r.client.GetJSON(ctx, url, &resp); err != nil {
		if httpErr, ok := err.(*core.HTTPError); ok && httpErr.IsNotFound() {
			return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name}
		}
		return nil, err
	}

	if len(resp.Hits.Hits) == 0 {
		return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name}
	}

	versions := make([]core.Version, len(resp.Hits.Hits))
	for i, hit := range resp.Hits.Hits {
		rel := hit.Source

		var publishedAt time.Time
		if rel.Date != "" {
			publishedAt, _ = time.Parse(time.RFC3339, rel.Date)
		}

		var status core.VersionStatus
		if rel.Status == "backpan" {
			status = core.StatusYanked
		}

		var integrity string
		if rel.Checksum != "" {
			integrity = "sha256-" + rel.Checksum
		}

		versions[i] = core.Version{
			Number:      rel.Version,
			PublishedAt: publishedAt,
			Licenses:    strings.Join(rel.License, ","),
			Status:      status,
			Integrity:   integrity,
		}
	}

	return versions, nil
}

// queryTerm quotes a value for the query of the release search, so that a
// version such as 1.004_001 or v1.2.3-TRIAL is not read as query syntax.
func queryTerm(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `"`, `\"`)
	return `"` + value + `"`
}

// FetchDependencies finds the release by distribution and version, whichever
// author uploaded it, so that releases that are no longer the newest are found
// as well. The search result already holds the dependencies.
func (r *Registry) FetchDependencies(ctx context.Context, name, version string) ([]core.Dependency, error) {
	distName := distributionName(name)
	params := neturl.Values{}
	params.Set("q", "distribution:"+queryTerm(distName)+" AND version:"+queryTerm(version))
	params.Set("size", "10")
	params.Set("_source", "name,distribution,version,author,dependency")
	endpoint := fmt.Sprintf("%s/v1/release/_search?%s", r.baseURL, params.Encode())

	var search releaseSearchResponse
	if err := r.client.GetJSON(ctx, endpoint, &search); err != nil {
		if httpErr, ok := err.(*core.HTTPError); ok && httpErr.IsNotFound() {
			return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name, Version: version}
		}
		return nil, err
	}

	// The search matches words, so make sure that this is the release asked for
	var resp *releaseInfo
	for i := range search.Hits.Hits {
		hit := &search.Hits.Hits[i].Source
		if hit.Version == version && hit.Distribution == distName {
			resp = hit
			break
		}
	}
	if resp == nil {
		return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name, Version: version}
	}

	var deps []core.Dependency
	for _, d := range resp.Dependency {
		// Skip perl itself
		if d.Module == "perl" {
			continue
		}

		scope := mapPhaseToScope(d.Phase, d.Relationship)
		optional := d.Relationship == "recommends" || d.Relationship == "suggests"

		deps = append(deps, core.Dependency{
			Name:         d.Module,
			Requirements: d.Version,
			Scope:        scope,
			Optional:     optional,
		})
	}

	return deps, nil
}

func mapPhaseToScope(phase, relationship string) core.Scope {
	if relationship == "recommends" || relationship == "suggests" {
		return core.Optional
	}

	switch phase {
	case "runtime":
		return core.Runtime
	case "test":
		return core.Test
	case "build", "configure":
		return core.Build
	case "develop":
		return core.Development
	default:
		return core.Runtime
	}
}

func (r *Registry) FetchMaintainers(ctx context.Context, name string) ([]core.Maintainer, error) {
	// The author of the newest release
	moduleResp, err := r.fetchLatest(ctx, name)
	if err != nil {
		return nil, err
	}

	if moduleResp.Author == "" {
		return nil, nil
	}

	// Fetch author details
	authorURL := fmt.Sprintf("%s/v1/author/%s", r.baseURL, moduleResp.Author)
	var authorResp authorResponse
	if err := r.client.GetJSON(ctx, authorURL, &authorResp); err != nil {
		// Return basic info if we can't get author details
		return []core.Maintainer{{Login: moduleResp.Author}}, nil
	}

	var email string
	if len(authorResp.Email) > 0 {
		email = authorResp.Email[0]
	}

	var website string
	if len(authorResp.Website) > 0 {
		website = authorResp.Website[0]
	}

	return []core.Maintainer{{
		UUID:  authorResp.PAUSEID,
		Login: authorResp.PAUSEID,
		Name:  authorResp.Name,
		Email: email,
		URL:   website,
	}}, nil
}

type URLs struct {
	baseURL string
}

func (u *URLs) Registry(name, version string) string {
	distName := strings.ReplaceAll(name, "::", "-")
	if version != "" {
		return fmt.Sprintf("https://metacpan.org/release/%s/%s-%s", getAuthorPlaceholder(), distName, version)
	}
	return fmt.Sprintf("https://metacpan.org/dist/%s", distName)
}

func getAuthorPlaceholder() string {
	// Without making an API call, we can't know the author
	// Return a generic dist URL instead
	return ""
}

func (u *URLs) Download(name, version string) string {
	if version == "" {
		return ""
	}
	distName := strings.ReplaceAll(name, "::", "-")
	// CPAN download URLs require the author, which we don't have without an API call
	// Return a search URL that will redirect
	return fmt.Sprintf("https://cpan.metacpan.org/authors/id/%s-%s.tar.gz", distName, version)
}

func (u *URLs) Documentation(name, version string) string {
	moduleName := strings.ReplaceAll(name, "-", "::")
	if version != "" {
		return fmt.Sprintf("https://metacpan.org/pod/release/%s-%s/%s", strings.ReplaceAll(name, "::", "-"), version, moduleName)
	}
	return fmt.Sprintf("https://metacpan.org/pod/%s", moduleName)
}

func (u *URLs) PURL(name, version string) string {
	distName := strings.ReplaceAll(name, "::", "-")
	if version != "" {
		return fmt.Sprintf("pkg:cpan/%s@%s", distName, version)
	}
	return fmt.Sprintf("pkg:cpan/%s", distName)
}
