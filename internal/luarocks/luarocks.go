// Package luarocks provides a registry client for Lua packages.
package luarocks

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/git-pkgs/registries/internal/core"
	"github.com/git-pkgs/registries/internal/urlparser"
)

const (
	DefaultURL = "https://luarocks.org"
	ecosystem  = "luarocks"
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

	mu      sync.Mutex
	index   map[string][]string // package to versions, newest first
	fetched time.Time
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

// manifest is the public package index, https://luarocks.org/manifest.json. Its
// repository maps each package to its versions, and only those names are read.
type manifest struct {
	Repository map[string]map[string]json.RawMessage `json:"repository"`
}

// manifestTTL is how long a downloaded manifest is reused. The manifest lists
// every package and is several megabytes.
const manifestTTL = 10 * time.Minute

// versionsOf returns the versions of a package, newest first, along with the
// name the manifest lists it under. Package names are not case sensitive.
func (r *Registry) versionsOf(ctx context.Context, name string) (string, []string, error) {
	index, err := r.packageIndex(ctx)
	if err != nil {
		return "", nil, err
	}
	key := strings.ToLower(name)
	versions, ok := index[key]
	if !ok || len(versions) == 0 {
		return "", nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name}
	}
	return key, versions, nil
}

func (r *Registry) packageIndex(ctx context.Context) (map[string][]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.index != nil && time.Since(r.fetched) < manifestTTL {
		return r.index, nil
	}

	body, err := r.client.GetBody(ctx, r.baseURL+"/manifest.json")
	if err != nil {
		return nil, err
	}
	var m manifest
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("decoding manifest: %w", err)
	}

	index := make(map[string][]string, len(m.Repository))
	for pkg, versions := range m.Repository {
		list := make([]string, 0, len(versions))
		for v := range versions {
			list = append(list, v)
		}
		sort.Slice(list, func(i, j int) bool { return compareVersions(list[i], list[j]) > 0 })
		index[strings.ToLower(pkg)] = list
	}
	r.index, r.fetched = index, time.Now()
	return index, nil
}

func (r *Registry) fetchRockspec(ctx context.Context, key, version string) (*rockspec, error) {
	body, err := r.client.GetBody(ctx, fmt.Sprintf("%s/%s-%s.rockspec", r.baseURL, key, version))
	if err != nil {
		if httpErr, ok := err.(*core.HTTPError); ok && httpErr.IsNotFound() {
			return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: key, Version: version}
		}
		return nil, err
	}
	return parseRockspec(string(body)), nil
}

// repositoryOf returns the source repository of a rockspec. Its source url is
// often a release tarball, which is not a repository, so only a git url or a
// known forge is read, and the homepage is tried when the source is neither.
func repositoryOf(spec *rockspec) string {
	for _, candidate := range []string{spec.Source.URL, spec.Description.Homepage} {
		if !isRepositoryURL(candidate) {
			continue
		}
		candidate = strings.TrimPrefix(strings.TrimPrefix(candidate, "git+"), "hg+")
		if repository := urlparser.Parse(candidate); repository != "" {
			return repository
		}
	}
	return ""
}

// parseMaintainer reads "Name <email>", or a bare address, from a rockspec maintainer.
func parseMaintainer(value string) core.Maintainer {
	value = strings.TrimSpace(value)
	if open := strings.LastIndex(value, "<"); open >= 0 && strings.HasSuffix(value, ">") {
		email := value[open+1 : len(value)-1]
		if strings.Contains(email, "@") && !strings.ContainsAny(email, "<> ") {
			return core.Maintainer{Name: strings.TrimSpace(value[:open]), Email: email}
		}
	}
	if strings.Contains(value, "@") && !strings.ContainsAny(value, "<> ") {
		return core.Maintainer{Email: value}
	}
	return core.Maintainer{Name: value}
}

func isRepositoryURL(rawURL string) bool {
	if strings.HasPrefix(rawURL, "git+") || strings.HasPrefix(rawURL, "git:") || strings.HasPrefix(rawURL, "git@") {
		return true
	}
	for _, forge := range []string{"github.com/", "gitlab.com/", "bitbucket.org/", "codeberg.org/", "git.sr.ht/"} {
		if strings.Contains(rawURL, forge) {
			return true
		}
	}
	return false
}

// latestVersion returns the newest version that is not a development one such
// as scm-1 or dev-1, or the newest of all when there is no other.
func latestVersion(versions []string) string {
	for _, v := range versions {
		if !isDevVersion(v) {
			return v
		}
	}
	return versions[0]
}

func (r *Registry) FetchPackage(ctx context.Context, name string) (*core.Package, error) {
	key, versions, err := r.versionsOf(ctx, name)
	if err != nil {
		return nil, err
	}
	latest := latestVersion(versions)
	spec, err := r.fetchRockspec(ctx, key, latest)
	if err != nil {
		return nil, err
	}

	description := spec.Description.Summary
	if description == "" {
		description, _, _ = strings.Cut(strings.TrimSpace(spec.Description.Detailed), "\n")
	}
	pkg := &core.Package{
		Name:          key,
		Description:   description,
		Homepage:      spec.Description.Homepage,
		Repository:    repositoryOf(spec),
		Licenses:      spec.Description.License,
		LatestVersion: latest,
		Keywords:      spec.Description.Labels,
	}
	if spec.Description.Maintainer != "" {
		pkg.Maintainers = []core.Maintainer{parseMaintainer(spec.Description.Maintainer)}
	}
	return pkg, nil
}

func (r *Registry) FetchVersions(ctx context.Context, name string) ([]core.Version, error) {
	_, versions, err := r.versionsOf(ctx, name)
	if err != nil {
		return nil, err
	}
	result := make([]core.Version, 0, len(versions))
	for _, v := range versions {
		result = append(result, core.Version{Number: v})
	}
	return result, nil
}

func (r *Registry) FetchDependencies(ctx context.Context, name, version string) ([]core.Dependency, error) {
	key, versions, err := r.versionsOf(ctx, name)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(versions, version) {
		return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name, Version: version}
	}
	spec, err := r.fetchRockspec(ctx, key, version)
	if err != nil {
		return nil, err
	}

	var deps []core.Dependency
	for _, dep := range spec.Dependencies {
		depName, requirements := parseDependency(dep)
		if depName == "" || depName == "lua" {
			continue
		}

		deps = append(deps, core.Dependency{
			Name:         depName,
			Requirements: requirements,
			Scope:        core.Runtime,
		})
	}

	sort.Slice(deps, func(i, j int) bool {
		return deps[i].Name < deps[j].Name
	})

	return deps, nil
}

// parseDependency parses a LuaRocks dependency string
// Format: "name version_constraint" or just "name"
// Examples: "lua >= 5.1", "lpeg", "luasocket >= 3.0"
func parseDependency(dep string) (name, requirements string) {
	dep = strings.TrimSpace(dep)
	parts := strings.SplitN(dep, " ", 2) //nolint:mnd // name version split
	name = parts[0]
	if len(parts) > 1 {
		requirements = strings.TrimSpace(parts[1])
	}
	return
}

func (r *Registry) FetchMaintainers(ctx context.Context, name string) ([]core.Maintainer, error) {
	key, versions, err := r.versionsOf(ctx, name)
	if err != nil {
		return nil, err
	}
	spec, err := r.fetchRockspec(ctx, key, latestVersion(versions))
	if err != nil {
		return nil, err
	}
	if spec.Description.Maintainer == "" {
		return nil, nil
	}
	return []core.Maintainer{parseMaintainer(spec.Description.Maintainer)}, nil
}

type URLs struct {
	baseURL string
}

func (u *URLs) Registry(name, version string) string {
	if version != "" {
		return fmt.Sprintf("%s/modules/%s/%s", u.baseURL, name, version)
	}
	return fmt.Sprintf("%s/modules/%s", u.baseURL, name)
}

func (u *URLs) Download(name, version string) string {
	// LuaRocks doesn't have a standardized download URL format
	return ""
}

func (u *URLs) Documentation(name, version string) string {
	return u.Registry(name, version)
}

func (u *URLs) PURL(name, version string) string {
	if version != "" {
		return fmt.Sprintf("pkg:luarocks/%s@%s", name, version)
	}
	return fmt.Sprintf("pkg:luarocks/%s", name)
}
