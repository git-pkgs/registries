// Package hex provides a registry client for hex.pm (Elixir/Erlang).
package hex

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/git-pkgs/registries/internal/core"
	"github.com/git-pkgs/registries/internal/urlparser"
)

const (
	DefaultURL = "https://hex.pm"
	ecosystem  = "hex"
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

type packageResponse struct {
	Name     string        `json:"name"`
	Meta     metaInfo      `json:"meta"`
	Releases []releaseInfo `json:"releases"`
	// Retirements holds the retired releases by version.
	Retirements map[string]retirementInfo `json:"retirements"`
	Downloads   downloadsInfo             `json:"downloads"`
	Owners      []ownerInfo               `json:"owners"`
}

type retirementInfo struct {
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

type metaInfo struct {
	Description string            `json:"description"`
	Licenses    []string          `json:"licenses"`
	Links       map[string]string `json:"links"`
}

type releaseInfo struct {
	Version    string        `json:"version"`
	InsertedAt string        `json:"inserted_at"`
	Downloads  downloadsInfo `json:"downloads"`
}

type downloadsInfo struct {
	All int `json:"all"`
}

type ownerInfo struct {
	Username string `json:"username"`
	Email    string `json:"email"`
}

type versionResponse struct {
	Version      string                     `json:"version"`
	InsertedAt   string                     `json:"inserted_at"`
	Checksum     string                     `json:"checksum"`
	Downloads    int                        `json:"downloads"`
	Retirement   map[string]interface{}     `json:"retirement"`
	Requirements map[string]requirementInfo `json:"requirements"`
}

type requirementInfo struct {
	Requirement string `json:"requirement"`
	Optional    bool   `json:"optional"`
	App         string `json:"app"`
}

func (r *Registry) FetchPackage(ctx context.Context, name string) (*core.Package, error) {
	url := fmt.Sprintf("%s/api/packages/%s", r.baseURL, name)

	var resp packageResponse
	if err := r.client.GetJSON(ctx, url, &resp); err != nil {
		if httpErr, ok := err.(*core.HTTPError); ok && httpErr.IsNotFound() {
			return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name}
		}
		return nil, err
	}

	links := make(map[string]string)
	for k, v := range resp.Meta.Links {
		links[strings.ToLower(k)] = v
	}

	var homepage, repository string
	for _, key := range []string{"github", "repository", "source", "source code", "code"} {
		if link := links[key]; link != "" {
			repository = urlparser.Parse(link)
			if repository != "" {
				break
			}
		}
	}
	for k, v := range links {
		if k != "github" && homepage == "" {
			homepage = v
		}
	}
	if repository == "" {
		for _, link := range links {
			if parsed := urlparser.CanonicalURL(link); parsed != "" {
				repository = parsed
				break
			}
		}
	}

	var maintainers []core.Maintainer
	if len(resp.Owners) > 0 {
		maintainers = convertOwners(resp.Owners)
	}

	return &core.Package{
		Name:        resp.Name,
		Description: resp.Meta.Description,
		Homepage:    homepage,
		Repository:  repository,
		Licenses:    strings.Join(resp.Meta.Licenses, ","),
		Metadata: map[string]any{
			"downloads": resp.Downloads.All,
			"links":     resp.Meta.Links,
		},
		Maintainers:  maintainers,
		FundingLinks: core.FundingLinksFromLabels(resp.Meta.Links),
	}, nil
}

// FetchVersions lists the releases with one request. The package response has
// their dates and downloads and which of them are retired, but not their
// checksums: those are only in the response for a single release, so Integrity
// is empty here. FetchVersion makes that request for one release.
//
// The API of hex.pm allows 100 requests a minute for each address, so asking
// for a release at a time, as this once did, could not finish for a package with
// more releases than that (phoenix has almost 200), and left nothing for the
// next call.
func (r *Registry) FetchVersions(ctx context.Context, name string) ([]core.Version, error) {
	url := fmt.Sprintf("%s/api/packages/%s", r.baseURL, name)

	var resp packageResponse
	if err := r.client.GetJSON(ctx, url, &resp); err != nil {
		if httpErr, ok := err.(*core.HTTPError); ok && httpErr.IsNotFound() {
			return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name}
		}
		return nil, err
	}

	versions := make([]core.Version, 0, len(resp.Releases))
	for _, rel := range resp.Releases {
		var retirement *retirementInfo
		if retired, ok := resp.Retirements[rel.Version]; ok {
			retirement = &retired
		}
		versions = append(versions, newVersion(rel.Version, rel.InsertedAt, "", rel.Downloads.All, retirement))
	}

	return versions, nil
}

// FetchVersion retrieves one release, with its checksum as Integrity. It makes
// one request, and the response is the only place with the checksum.
func (r *Registry) FetchVersion(ctx context.Context, name, version string) (*core.Version, error) {
	url := fmt.Sprintf("%s/api/packages/%s/releases/%s", r.baseURL, name, version)

	var resp versionResponse
	if err := r.client.GetJSON(ctx, url, &resp); err != nil {
		if httpErr, ok := err.(*core.HTTPError); ok && httpErr.IsNotFound() {
			return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name, Version: version}
		}
		return nil, err
	}

	var retirement *retirementInfo
	if resp.Retirement != nil {
		retirement = &retirementInfo{}
		retirement.Reason, _ = resp.Retirement["reason"].(string)
		retirement.Message, _ = resp.Retirement["message"].(string)
	}

	v := newVersion(version, resp.InsertedAt, resp.Checksum, resp.Downloads, retirement)
	return &v, nil
}

func newVersion(number, insertedAt, checksum string, downloads int, retirement *retirementInfo) core.Version {
	var publishedAt time.Time
	if insertedAt != "" {
		publishedAt, _ = time.Parse(time.RFC3339, insertedAt)
	}

	var integrity string
	if checksum != "" {
		integrity = "sha256-" + checksum
	}

	v := core.Version{
		Number:      number,
		PublishedAt: publishedAt,
		Integrity:   integrity,
		Metadata:    map[string]any{"downloads": downloads},
	}
	if retirement != nil {
		v.Status = core.StatusRetracted
		v.Metadata["retirement"] = map[string]any{
			"reason":  retirement.Reason,
			"message": retirement.Message,
		}
	}
	return v
}

func (r *Registry) FetchDependencies(ctx context.Context, name, version string) ([]core.Dependency, error) {
	url := fmt.Sprintf("%s/api/packages/%s/releases/%s", r.baseURL, name, version)

	var resp versionResponse
	if err := r.client.GetJSON(ctx, url, &resp); err != nil {
		if httpErr, ok := err.(*core.HTTPError); ok && httpErr.IsNotFound() {
			return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name, Version: version}
		}
		return nil, err
	}

	deps := make([]core.Dependency, 0, len(resp.Requirements))
	for depName, req := range resp.Requirements {
		scope := core.Runtime
		if req.Optional {
			scope = core.Optional
		}

		deps = append(deps, core.Dependency{
			Name:         depName,
			Requirements: req.Requirement,
			Scope:        scope,
			Optional:     req.Optional,
		})
	}

	return deps, nil
}

func (r *Registry) FetchMaintainers(ctx context.Context, name string) ([]core.Maintainer, error) {
	url := fmt.Sprintf("%s/api/packages/%s", r.baseURL, name)

	var resp packageResponse
	if err := r.client.GetJSON(ctx, url, &resp); err != nil {
		if httpErr, ok := err.(*core.HTTPError); ok && httpErr.IsNotFound() {
			return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name}
		}
		return nil, err
	}

	return convertOwners(resp.Owners), nil
}

func convertOwners(owners []ownerInfo) []core.Maintainer {
	maintainers := make([]core.Maintainer, len(owners))
	for i, owner := range owners {
		maintainers[i] = core.Maintainer{
			UUID:  owner.Username,
			Login: owner.Username,
			Email: owner.Email,
		}
	}
	return maintainers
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
	return fmt.Sprintf("https://repo.hex.pm/tarballs/%s-%s.tar", name, version)
}

func (u *URLs) Documentation(name, version string) string {
	if version != "" {
		return fmt.Sprintf("https://hexdocs.pm/%s/%s", name, version)
	}
	return fmt.Sprintf("https://hexdocs.pm/%s", name)
}

func (u *URLs) PURL(name, version string) string {
	if version != "" {
		return fmt.Sprintf("pkg:hex/%s@%s", name, version)
	}
	return fmt.Sprintf("pkg:hex/%s", name)
}
