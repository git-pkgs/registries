// Package nimble provides a registry client for Nim packages.
package nimble

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/git-pkgs/registries/internal/core"
	"github.com/git-pkgs/registries/internal/urlparser"
	"github.com/git-pkgs/vers"
)

const (
	// DefaultURL is the Nimble package directory, which the links to a package
	// point at.
	DefaultURL = "https://nimble.directory"

	// DefaultCatalogURL is the official package catalog. The directory serves
	// the same file at /packages.json, but it is often down.
	DefaultCatalogURL = "https://raw.githubusercontent.com/nim-lang/packages/master/packages.json"

	ecosystem = "nimble"
)

func init() {
	core.Register(ecosystem, DefaultURL, func(baseURL string, client *core.Client) core.Registry {
		return New(baseURL, client)
	})
}

type Registry struct {
	baseURL    string
	catalogURL string
	client     *core.Client
	urls       *URLs

	mu      sync.Mutex
	entries map[string]*catalogEntry // by normalized name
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
	r.catalogURL = DefaultCatalogURL
	if r.baseURL != DefaultURL {
		r.catalogURL = r.baseURL + "/packages.json"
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

// catalogEntry is one entry of the Nimble package catalog. An alias entry has
// only a name and the alias, which is the name the package has been renamed to.
type catalogEntry struct {
	Name        string   `json:"name"`
	Alias       string   `json:"alias"`
	URL         string   `json:"url"`
	Method      string   `json:"method"`
	Tags        []string `json:"tags"`
	Description string   `json:"description"`
	License     string   `json:"license"`
	Web         string   `json:"web"`
	Doc         string   `json:"doc"`
	Docs        string   `json:"docs"`
	Subdir      string   `json:"subdir"`
	Author      string   `json:"author"`
}

const catalogTTL = 10 * time.Minute

// normalizeName compares package names the way Nimble does: without case and
// without underscores.
func normalizeName(name string) string {
	return strings.ToLower(strings.ReplaceAll(name, "_", ""))
}

func (r *Registry) catalog(ctx context.Context) (map[string]*catalogEntry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.entries != nil && time.Since(r.fetched) < catalogTTL {
		return r.entries, nil
	}

	var list []*catalogEntry
	if err := r.client.GetJSON(ctx, r.catalogURL, &list); err != nil {
		return nil, err
	}

	entries := make(map[string]*catalogEntry, len(list))
	for _, e := range list {
		entries[normalizeName(e.Name)] = e
	}
	r.entries, r.fetched = entries, time.Now()
	return entries, nil
}

// lookup finds a package in the catalog and follows its aliases to the package
// it has been renamed to. The returned bool tells whether an alias was followed.
func (r *Registry) lookup(ctx context.Context, name string) (*catalogEntry, bool, error) {
	entries, err := r.catalog(ctx)
	if err != nil {
		return nil, false, err
	}

	entry, ok := entries[normalizeName(name)]
	if !ok {
		return nil, false, &core.NotFoundError{Ecosystem: ecosystem, Name: name}
	}

	seen := map[string]bool{normalizeName(entry.Name): true}
	followed := false
	for entry.Alias != "" {
		target := normalizeName(entry.Alias)
		if seen[target] {
			return nil, false, fmt.Errorf("nimble: alias loop in the package catalog at %s", entry.Name)
		}
		seen[target] = true
		next, ok := entries[target]
		if !ok {
			return nil, false, &core.NotFoundError{Ecosystem: ecosystem, Name: entry.Alias}
		}
		entry, followed = next, true
	}
	return entry, followed, nil
}

func (r *Registry) FetchPackage(ctx context.Context, name string) (*core.Package, error) {
	entry, aliased, err := r.lookup(ctx, name)
	if err != nil {
		return nil, err
	}

	// Use web URL as homepage, or fall back to repository URL
	homepage := entry.Web
	if homepage == "" {
		homepage = entry.URL
	}

	metadata := map[string]any{
		"method": entry.Method,
		"doc":    cmp.Or(entry.Doc, entry.Docs),
	}
	if aliased {
		metadata["alias"] = name
	}
	repoURL, querySubdir := splitRepositoryURL(entry.URL)
	if subdir := cmp.Or(entry.Subdir, querySubdir); subdir != "" {
		metadata["subdir"] = subdir
	}
	if entry.Author != "" {
		metadata["author"] = entry.Author
	}

	return &core.Package{
		Name:        entry.Name,
		Description: entry.Description,
		Homepage:    homepage,
		Repository:  urlparser.Parse(repoURL),
		Licenses:    entry.License,
		Keywords:    entry.Tags,
		Metadata:    metadata,
	}, nil
}

// splitRepositoryURL separates a catalog URL from its ?subdir= query, which
// names the package directory in a repository that holds several packages.
func splitRepositoryURL(raw string) (repoURL, subdir string) {
	base, query, found := strings.Cut(raw, "?")
	if !found {
		return strings.TrimRight(raw, "/"), ""
	}
	values, _ := url.ParseQuery(query)
	return strings.TrimRight(base, "/"), values.Get("subdir")
}

// FetchVersions lists the release tags of the package repository, as Nimble
// does when it looks for versions to install.
func (r *Registry) FetchVersions(ctx context.Context, name string) ([]core.Version, error) {
	entry, _, err := r.lookup(ctx, name)
	if err != nil {
		return nil, err
	}
	if entry.Method != "git" {
		return nil, fmt.Errorf("nimble: %s is a %q repository, and only git tags can be listed: %w", entry.Name, entry.Method, errors.ErrUnsupported)
	}

	repoURL, _ := splitRepositoryURL(entry.URL)
	body, err := r.client.GetBody(ctx, repoURL+"/info/refs?service=git-upload-pack")
	if err != nil {
		return nil, fmt.Errorf("listing the tags of %s: %w", repoURL, err)
	}
	tags, err := parseTags(body)
	if err != nil {
		return nil, fmt.Errorf("reading the tags of %s: %w", repoURL, err)
	}

	versions := make([]core.Version, 0, len(tags))
	for _, tag := range tags {
		number, ok := releaseVersion(tag)
		if !ok {
			continue
		}
		versions = append(versions, core.Version{
			Number:   number,
			Licenses: entry.License,
			Metadata: map[string]any{"tag": tag},
		})
	}

	slices.SortStableFunc(versions, func(a, b core.Version) int {
		return vers.Compare(b.Number, a.Number)
	})
	versions = slices.CompactFunc(versions, func(a, b core.Version) bool { return a.Number == b.Number })

	return versions, nil
}

func (r *Registry) FetchDependencies(ctx context.Context, name, version string) ([]core.Dependency, error) {
	return nil, fmt.Errorf("nimble: requirements are in the .nimble file of each version, which is not read: %w", errors.ErrUnsupported)
}

func (r *Registry) FetchMaintainers(ctx context.Context, name string) ([]core.Maintainer, error) {
	// The package catalog doesn't expose maintainer info
	// The owner info is typically in the git repository
	return nil, nil
}

type URLs struct {
	baseURL string
}

func (u *URLs) Registry(name, version string) string {
	if version != "" {
		return fmt.Sprintf("%s/pkg/%s/%s", u.baseURL, name, version)
	}
	return fmt.Sprintf("%s/pkg/%s", u.baseURL, name)
}

func (u *URLs) Download(name, version string) string {
	// Nimble packages are typically installed from git repos
	return ""
}

func (u *URLs) Documentation(name, version string) string {
	return fmt.Sprintf("%s/pkg/%s", u.baseURL, name)
}

func (u *URLs) PURL(name, version string) string {
	if version != "" {
		return fmt.Sprintf("pkg:nimble/%s@%s", name, version)
	}
	return fmt.Sprintf("pkg:nimble/%s", name)
}
