// Package haxelib provides a registry client for Haxe packages.
package haxelib

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/git-pkgs/registries/internal/core"
	"github.com/git-pkgs/registries/internal/urlparser"
)

const (
	DefaultURL = "https://lib.haxe.org"
	ecosystem  = "haxelib"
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

type infosResponse struct {
	Name         string
	Description  string
	Website      string
	License      string
	Owner        string
	CurVersion   string
	Downloads    int
	Tags         []string
	Contributors []contributor
	Versions     []versionInfo
}

type contributor struct {
	Name     string
	FullName string
}

type versionInfo struct {
	Name      string
	Date      string
	Comments  string
	Downloads int
}

const dateLayout = "2006-01-02 15:04:05"

const remotingPath = "/api/3.0/index.n"

func (r *Registry) call(ctx context.Context, method string, args ...string) (any, error) {
	endpoint := r.baseURL + remotingPath + "?" + url.Values{
		"__x": {serializeCall([]string{"api", method}, args...)},
	}.Encode()

	headers := http.Header{"X-Haxe-Remoting": {"1"}}
	body, _, err := r.client.GetBodyWithHeaders(ctx, endpoint, headers)
	if err != nil {
		return nil, err
	}
	return parseResponse(string(body))
}

func (r *Registry) infos(ctx context.Context, name string) (*infosResponse, error) {
	result, err := r.call(ctx, "infos", name)
	if err != nil {
		var remote *remoteException
		if errors.As(err, &remote) && strings.HasPrefix(remote.message, "No such Project") {
			return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name}
		}
		return nil, err
	}

	fields, ok := result.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("haxelib: api.infos for %s returned %T, not an object", name, result)
	}

	resp := &infosResponse{
		Name:        str(fields["name"]),
		Description: str(fields["desc"]),
		Website:     str(fields["website"]),
		License:     str(fields["license"]),
		Owner:       str(fields["owner"]),
		CurVersion:  str(fields["curversion"]),
		Downloads:   integer(fields["downloads"]),
	}
	for _, tag := range list(fields["tags"]) {
		resp.Tags = append(resp.Tags, str(tag))
	}
	for _, c := range list(fields["contributors"]) {
		obj, _ := c.(map[string]any)
		resp.Contributors = append(resp.Contributors, contributor{Name: str(obj["name"]), FullName: str(obj["fullname"])})
	}
	for _, v := range list(fields["versions"]) {
		obj, _ := v.(map[string]any)
		resp.Versions = append(resp.Versions, versionInfo{
			Name:      str(obj["name"]),
			Date:      str(obj["date"]),
			Comments:  str(obj["comments"]),
			Downloads: integer(obj["downloads"]),
		})
	}
	return resp, nil
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func integer(v any) int {
	n, _ := v.(int)
	return n
}

func list(v any) []any {
	l, _ := v.([]any)
	return l
}

func (r *Registry) FetchPackage(ctx context.Context, name string) (*core.Package, error) {
	resp, err := r.infos(ctx, name)
	if err != nil {
		return nil, err
	}

	contributors := make([]string, 0, len(resp.Contributors))
	for _, c := range resp.Contributors {
		contributors = append(contributors, c.Name)
	}

	return &core.Package{
		Name:          resp.Name,
		Description:   resp.Description,
		Homepage:      resp.Website,
		Repository:    urlparser.CanonicalURL(resp.Website),
		Licenses:      resp.License,
		Keywords:      resp.Tags,
		LatestVersion: resp.CurVersion,
		Metadata: map[string]any{
			"owner":        resp.Owner,
			"downloads":    resp.Downloads,
			"contributors": contributors,
		},
	}, nil
}

func (r *Registry) FetchVersions(ctx context.Context, name string) ([]core.Version, error) {
	resp, err := r.infos(ctx, name)
	if err != nil {
		return nil, err
	}

	versions := make([]core.Version, 0, len(resp.Versions))
	for _, v := range resp.Versions {
		version := core.Version{
			Number:   v.Name,
			Licenses: resp.License,
			Metadata: map[string]any{
				"comments": v.Comments,
			},
		}
		if published, err := time.Parse(dateLayout, v.Date); err == nil {
			version.PublishedAt = published
		}
		versions = append(versions, version)
	}

	// Reverse to get newest first (Haxelib returns oldest first)
	slices.Reverse(versions)

	return versions, nil
}

type manifest struct {
	Dependencies map[string]any `json:"dependencies"`
}

// FetchDependencies reads the dependencies from the haxelib.json of a version,
// as api.infos does not include them.
func (r *Registry) FetchDependencies(ctx context.Context, name, version string) ([]core.Dependency, error) {
	manifestURL := fmt.Sprintf("%s/p/%s/%s/raw-files/haxelib.json", r.baseURL, url.PathEscape(name), url.PathEscape(version))

	var m manifest
	if err := r.client.GetJSON(ctx, manifestURL, &m); err != nil {
		if httpErr, ok := err.(*core.HTTPError); ok && httpErr.IsNotFound() {
			return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name, Version: version}
		}
		// lib.haxe.org answers 500 for a package or version it does not have, so
		// ask api.infos whether it exists before reporting the failure.
		resp, infoErr := r.infos(ctx, name)
		if infoErr != nil {
			var notFound *core.NotFoundError
			if errors.As(infoErr, &notFound) {
				return nil, infoErr
			}
			return nil, err
		}
		if !slices.ContainsFunc(resp.Versions, func(v versionInfo) bool { return v.Name == version }) {
			return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name, Version: version}
		}
		return nil, err
	}

	var deps []core.Dependency
	for depName, constraint := range m.Dependencies {
		deps = append(deps, core.Dependency{
			Name:         depName,
			Requirements: str(constraint),
			Scope:        core.Runtime,
		})
	}

	// Sort for consistent output
	sort.Slice(deps, func(i, j int) bool {
		return deps[i].Name < deps[j].Name
	})

	return deps, nil
}

func (r *Registry) FetchMaintainers(ctx context.Context, name string) ([]core.Maintainer, error) {
	resp, err := r.infos(ctx, name)
	if err != nil {
		return nil, err
	}

	var maintainers []core.Maintainer

	if resp.Owner != "" {
		maintainers = append(maintainers, core.Maintainer{
			Login: resp.Owner,
			Role:  "owner",
		})
	}

	for _, c := range resp.Contributors {
		if c.Name != resp.Owner {
			maintainers = append(maintainers, core.Maintainer{
				Login: c.Name,
				Name:  c.FullName,
				Role:  "contributor",
			})
		}
	}

	return maintainers, nil
}

type URLs struct {
	baseURL string
}

func (u *URLs) Registry(name, version string) string {
	if version != "" {
		return fmt.Sprintf("%s/p/%s/%s", u.baseURL, name, version)
	}
	return fmt.Sprintf("%s/p/%s", u.baseURL, name)
}

func (u *URLs) Download(name, version string) string {
	if version == "" {
		return ""
	}
	return fmt.Sprintf("%s/files/%s-%s.zip", u.baseURL, name, version)
}

func (u *URLs) Documentation(name, version string) string {
	return fmt.Sprintf("%s/p/%s", u.baseURL, name)
}

func (u *URLs) PURL(name, version string) string {
	if version != "" {
		return fmt.Sprintf("pkg:haxelib/%s@%s", name, version)
	}
	return fmt.Sprintf("pkg:haxelib/%s", name)
}
