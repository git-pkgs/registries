// Package chef provides a registry client for Chef Supermarket.
package chef

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/git-pkgs/registries/internal/core"
)

const (
	DefaultURL = "https://supermarket.chef.io"
	ecosystem  = "chef"

	// fetchConcurrency bounds the version documents FetchVersions reads at
	// once.
	fetchConcurrency = 8
)

func init() {
	core.Register(ecosystem, DefaultURL, func(baseURL string, client *core.Client) core.Registry {
		return New(baseURL, client)
	})
}

// Registry reads a public or private Supermarket server. Requests go
// through the supplied client, so its transport can authenticate to a
// private server.
//
// The universe, Supermarket's whole dependency graph, is downloaded at most
// once per Registry and kept for its lifetime. Callers resolving many
// cookbooks should reuse one Registry.
type Registry struct {
	baseURL string
	base    *url.URL
	baseErr error
	client  *core.Client
	urls    *URLs

	mu       sync.Mutex
	universe map[string]map[string]universeEntry
}

func New(baseURL string, client *core.Client) *Registry {
	if baseURL == "" {
		baseURL = DefaultURL
	}
	if client == nil {
		client = core.DefaultClient()
	}
	baseURL = strings.TrimSuffix(baseURL, "/")
	r := &Registry{baseURL: baseURL, client: client}
	r.base, r.baseErr = url.Parse(baseURL)
	if r.baseErr == nil && (r.base.Scheme == "" || r.base.Host == "") {
		r.baseErr = fmt.Errorf("chef: registry URL %q is not absolute", baseURL)
	}
	r.urls = &URLs{baseURL: baseURL}
	return r
}

func (r *Registry) Ecosystem() string {
	return ecosystem
}

func (r *Registry) URLs() core.URLBuilder { //nolint:ireturn
	return r.urls
}

// cookbookResponse is GET /api/v1/cookbooks/{name}.
type cookbookResponse struct {
	Name          string   `json:"name"`
	Maintainer    string   `json:"maintainer"`
	Description   string   `json:"description"`
	Category      string   `json:"category"`
	LatestVersion string   `json:"latest_version"`
	SourceURL     string   `json:"source_url"`
	IssuesURL     string   `json:"issues_url"`
	CreatedAt     string   `json:"created_at"`
	UpdatedAt     string   `json:"updated_at"`
	UpForAdoption *bool    `json:"up_for_adoption"`
	Deprecated    bool     `json:"deprecated"`
	Replacement   string   `json:"replacement"`
	Versions      []string `json:"versions"`
	Metrics       *struct {
		Downloads struct {
			Total *int64 `json:"total"`
		} `json:"downloads"`
		Followers     *int64 `json:"followers"`
		Collaborators *int64 `json:"collaborators"`
	} `json:"metrics"`
}

// versionResponse is a cookbook version document, read from a URL the
// cookbook document lists.
type versionResponse struct {
	License         string            `json:"license"`
	TarballFileSize int64             `json:"tarball_file_size"`
	Version         string            `json:"version"`
	PublishedAt     string            `json:"published_at"`
	File            string            `json:"file"`
	Supports        map[string]string `json:"supports"`
	Dependencies    map[string]string `json:"dependencies"`
	QualityMetrics  []qualityMetric   `json:"quality_metrics"`
}

type qualityMetric struct {
	Name     string `json:"name"`
	Failed   bool   `json:"failed"`
	Feedback string `json:"feedback"`
}

// universeEntry is one cookbook version in /universe. Only its dependencies
// are kept.
type universeEntry struct {
	Dependencies map[string]string `json:"dependencies"`
}

// versionRef is a version URL from a cookbook document and the version it
// names.
type versionRef struct {
	url    *url.URL
	number string // "" when the URL doesn't end in /versions/{version}
}

func (r *Registry) cookbookURL(name string) string {
	return r.baseURL + "/api/v1/cookbooks/" + url.PathEscape(name)
}

func isNotFound(err error) bool {
	var httpErr *core.HTTPError
	return errors.As(err, &httpErr) && httpErr.IsNotFound()
}

// fetchCookbook returns the cookbook document and the URL it was served
// from after redirects, which its relative URLs resolve against.
func (r *Registry) fetchCookbook(ctx context.Context, name string) (*cookbookResponse, *url.URL, error) {
	if r.baseErr != nil {
		return nil, nil, r.baseErr
	}
	var cb cookbookResponse
	docURL, err := r.client.GetJSONWithFinalURL(ctx, r.cookbookURL(name), &cb)
	if err != nil {
		if isNotFound(err) {
			return nil, nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name}
		}
		return nil, nil, err
	}
	return &cb, docURL, nil
}

// sameOrigin reports whether a and b share a scheme, host and port, with
// default ports made explicit, since the universe writes them out.
func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) &&
		strings.EqualFold(a.Hostname(), b.Hostname()) &&
		effectivePort(a) == effectivePort(b)
}

func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return "443"
	case "http":
		return "80"
	}
	return ""
}

// versionRefs resolves the cookbook document's version URLs. The client
// follows them as given rather than rebuilding routes from version strings,
// but only on the registry's origin or the one that served the document, so
// a listing cannot send the caller's credentials elsewhere.
func (r *Registry) versionRefs(cb *cookbookResponse, docURL *url.URL) ([]versionRef, error) {
	refs := make([]versionRef, 0, len(cb.Versions))
	for _, raw := range cb.Versions {
		u, err := docURL.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("chef: cookbook %s lists a malformed version URL %q: %w", cb.Name, raw, err)
		}
		if !sameOrigin(u, docURL) && !sameOrigin(u, r.base) {
			return nil, fmt.Errorf("chef: cookbook %s lists version URL %q outside the registry", cb.Name, u.Redacted())
		}
		refs = append(refs, versionRef{url: u, number: versionFromURL(u)})
	}
	return refs, nil
}

// versionFromURL returns the version a cookbook version URL names, exactly
// as published: Supermarket puts the version string in the path unchanged,
// so 0.1.1%0A names "0.1.1\n".
func versionFromURL(u *url.URL) string {
	dir, version, ok := cutLast(strings.TrimSuffix(u.Path, "/"))
	if !ok || version == "" {
		return ""
	}
	if _, parent, ok := cutLast(dir); !ok || parent != "versions" {
		return ""
	}
	return version
}

func cutLast(p string) (dir, last string, ok bool) {
	i := strings.LastIndexByte(p, '/')
	if i < 0 {
		return "", "", false
	}
	return p[:i], p[i+1:], true
}

// nameFromURL returns the cookbook a cookbook URL names, such as a
// deprecated cookbook's replacement.
func nameFromURL(base *url.URL, raw string) string {
	u, err := base.Parse(raw)
	if err != nil {
		return ""
	}
	dir, name, ok := cutLast(strings.TrimSuffix(u.Path, "/"))
	if !ok || !strings.HasSuffix(dir, "/cookbooks") {
		return ""
	}
	return name
}

func (r *Registry) FetchPackage(ctx context.Context, name string) (*core.Package, error) {
	cb, docURL, err := r.fetchCookbook(ctx, name)
	if err != nil {
		return nil, err
	}

	pkg := &core.Package{
		Name:        cb.Name,
		Description: cb.Description,
		Repository:  cb.SourceURL,
		Maintainers: r.maintainers(cb),
		Metadata:    map[string]any{"deprecated": cb.Deprecated},
	}
	if pkg.Name == "" {
		pkg.Name = name
	}
	if cb.LatestVersion != "" {
		if u, err := docURL.Parse(cb.LatestVersion); err == nil {
			pkg.LatestVersion = versionFromURL(u)
		}
	}

	setString(pkg.Metadata, "category", cb.Category)
	setString(pkg.Metadata, "issues_url", cb.IssuesURL)
	setString(pkg.Metadata, "created_at", cb.CreatedAt)
	setString(pkg.Metadata, "updated_at", cb.UpdatedAt)
	if cb.UpForAdoption != nil {
		pkg.Metadata["up_for_adoption"] = *cb.UpForAdoption
	}
	if cb.Replacement != "" {
		pkg.Metadata["replacement_url"] = cb.Replacement
		setString(pkg.Metadata, "replacement", nameFromURL(docURL, cb.Replacement))
	}
	if m := cb.Metrics; m != nil {
		if m.Downloads.Total != nil {
			pkg.Metadata["downloads"] = *m.Downloads.Total
		}
		if m.Followers != nil {
			pkg.Metadata["followers"] = *m.Followers
		}
		if m.Collaborators != nil {
			pkg.Metadata["collaborators"] = *m.Collaborators
		}
	}
	return pkg, nil
}

func setString(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}

// FetchVersions lists the versions in the cookbook document, newest first
// as Supermarket orders them, then reads each version's document for its
// license, publication time, download and supported platforms. A listed
// version whose document is not found, such as one published with a
// trailing newline that its own route can't serve, is returned with its
// number alone.
func (r *Registry) FetchVersions(ctx context.Context, name string) ([]core.Version, error) {
	cb, docURL, err := r.fetchCookbook(ctx, name)
	if err != nil {
		return nil, err
	}
	refs, err := r.versionRefs(cb, docURL)
	if err != nil {
		return nil, err
	}

	versions := make([]core.Version, len(refs))
	found := make([]bool, len(refs))
	err = parallel(ctx, len(refs), func(ctx context.Context, i int) error {
		v, err := r.fetchVersion(ctx, refs[i], cb.Deprecated)
		if err != nil {
			return err
		}
		if v != nil {
			versions[i], found[i] = *v, true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	out := versions[:0]
	for i, v := range versions {
		if found[i] {
			out = append(out, v)
		}
	}
	return out, nil
}

// FetchVersion reads one version through the URL its cookbook lists.
func (r *Registry) FetchVersion(ctx context.Context, name, version string) (*core.Version, error) {
	cb, ref, err := r.findVersion(ctx, name, version)
	if err != nil {
		return nil, err
	}
	v, err := r.fetchVersion(ctx, ref, cb.Deprecated)
	if err != nil {
		return nil, err
	}
	if v == nil {
		return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name, Version: version}
	}
	return v, nil
}

func (r *Registry) findVersion(ctx context.Context, name, version string) (*cookbookResponse, versionRef, error) {
	cb, docURL, err := r.fetchCookbook(ctx, name)
	if err != nil {
		return nil, versionRef{}, err
	}
	refs, err := r.versionRefs(cb, docURL)
	if err != nil {
		return nil, versionRef{}, err
	}
	for _, ref := range refs {
		if ref.number == version {
			return cb, ref, nil
		}
	}
	return nil, versionRef{}, &core.NotFoundError{Ecosystem: ecosystem, Name: name, Version: version}
}

// fetchVersion reads a version document. A document that is not found
// gives the number from the URL alone, or nil when the URL names none.
func (r *Registry) fetchVersion(ctx context.Context, ref versionRef, deprecated bool) (*core.Version, error) {
	doc, err := r.fetchVersionDoc(ctx, ref)
	if err != nil {
		if !isNotFound(err) {
			return nil, err
		}
		if ref.number == "" {
			return nil, nil // nothing to name the version by
		}
		v := &core.Version{Number: ref.number, Metadata: map[string]any{"url": ref.url.String()}}
		if deprecated {
			v.Status = core.StatusDeprecated
		}
		return v, nil
	}

	v := &core.Version{
		Number:   doc.Version,
		Licenses: doc.License,
		Metadata: map[string]any{"url": ref.url.String()},
	}
	if v.Number == "" {
		v.Number = ref.number
	}
	if deprecated {
		v.Status = core.StatusDeprecated
	}
	if t, err := time.Parse(time.RFC3339, doc.PublishedAt); err == nil {
		v.PublishedAt = t
	}
	if doc.File != "" {
		if u, err := ref.url.Parse(doc.File); err == nil {
			v.Artifacts = []core.Artifact{{URL: u.String(), Size: doc.TarballFileSize}}
		}
	}
	if len(doc.Supports) > 0 {
		v.Metadata["supports"] = doc.Supports
	}
	if len(doc.QualityMetrics) > 0 {
		metrics := make([]map[string]any, 0, len(doc.QualityMetrics))
		for _, m := range doc.QualityMetrics {
			metric := map[string]any{"name": m.Name, "failed": m.Failed}
			setString(metric, "feedback", m.Feedback)
			metrics = append(metrics, metric)
		}
		v.Metadata["quality_metrics"] = metrics
	}
	return v, nil
}

func (r *Registry) fetchVersionDoc(ctx context.Context, ref versionRef) (*versionResponse, error) {
	var doc versionResponse
	if err := r.client.GetJSON(ctx, ref.url.String(), &doc); err != nil {
		return nil, err
	}
	return &doc, nil
}

// FetchDependencies reads a version's dependencies from the universe,
// downloaded once per Registry. A cookbook or version the cached universe
// doesn't have, such as one published since it was read, is read from its
// version document instead. Dependencies are runtime ones; Chef cookbooks
// declare no other kind.
func (r *Registry) FetchDependencies(ctx context.Context, name, version string) ([]core.Dependency, error) {
	universe, err := r.loadUniverse(ctx)
	if err != nil {
		return nil, err
	}
	if entry, ok := universe[name][version]; ok {
		return dependencies(name, entry.Dependencies), nil
	}

	_, ref, err := r.findVersion(ctx, name, version)
	if err != nil {
		return nil, err
	}
	doc, err := r.fetchVersionDoc(ctx, ref)
	if err != nil {
		if isNotFound(err) {
			return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name, Version: version}
		}
		return nil, err
	}
	return dependencies(name, doc.Dependencies), nil
}

// dependencies sorts a constraint map by name. A cookbook depending on
// itself is left out, as the universe leaves it out.
func dependencies(name string, constraints map[string]string) []core.Dependency {
	deps := make([]core.Dependency, 0, len(constraints))
	for dep, constraint := range constraints {
		if dep == name {
			continue
		}
		deps = append(deps, core.Dependency{Name: dep, Requirements: constraint, Scope: core.Runtime})
	}
	sort.Slice(deps, func(i, j int) bool { return deps[i].Name < deps[j].Name })
	return deps
}

// loadUniverse reads /universe once. The body is limited by the client's
// MaxStreamSize: a larger one fails with ErrResponseTooLarge, and a
// truncated one fails to decode, so a partial graph is never kept. A
// failure is not cached.
func (r *Registry) loadUniverse(ctx context.Context) (map[string]map[string]universeEntry, error) {
	if r.baseErr != nil {
		return nil, r.baseErr
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.universe != nil {
		return r.universe, nil
	}

	var universe map[string]map[string]universeEntry
	err := r.client.StreamJSON(ctx, r.baseURL+"/universe", func(dec *json.Decoder) error {
		return dec.Decode(&universe)
	})
	if err != nil {
		return nil, fmt.Errorf("chef: reading universe: %w", err)
	}
	if universe == nil {
		universe = map[string]map[string]universeEntry{}
	}
	r.universe = universe
	return universe, nil
}

// FetchMaintainers returns the cookbook's owner.
func (r *Registry) FetchMaintainers(ctx context.Context, name string) ([]core.Maintainer, error) {
	cb, _, err := r.fetchCookbook(ctx, name)
	if err != nil {
		return nil, err
	}
	return r.maintainers(cb), nil
}

func (r *Registry) maintainers(cb *cookbookResponse) []core.Maintainer {
	if cb.Maintainer == "" {
		return nil
	}
	return []core.Maintainer{{
		Login: cb.Maintainer,
		URL:   r.baseURL + "/users/" + url.PathEscape(cb.Maintainer),
		Role:  "owner",
	}}
}

// parallel runs fn for 0..n-1 with at most fetchConcurrency at once and
// returns the first error, cancelling the rest.
func parallel(ctx context.Context, n int, fn func(context.Context, int) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
	)
	work := make(chan int)
	for range min(fetchConcurrency, n) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range work {
				if err := fn(ctx, i); err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
						cancel()
					}
					mu.Unlock()
				}
			}
		}()
	}
send:
	for i := range n {
		select {
		case work <- i:
		case <-ctx.Done():
			break send
		}
	}
	close(work)
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	return ctx.Err()
}

// URLs builds Supermarket URLs from a cookbook name and version.
type URLs struct {
	baseURL string
}

func (u *URLs) Registry(name, version string) string {
	page := u.baseURL + "/cookbooks/" + url.PathEscape(name)
	if version != "" {
		page += "/versions/" + url.PathEscape(version)
	}
	return page
}

// Download returns the route a version document's file field names.
// Versions from FetchVersions carry the URL the server gave instead.
func (u *URLs) Download(name, version string) string {
	if version == "" {
		return ""
	}
	return u.baseURL + "/api/v1/cookbooks/" + url.PathEscape(name) + "/versions/" + url.PathEscape(version) + "/download"
}

func (u *URLs) Documentation(name, version string) string {
	return u.Registry(name, version)
}

// PURL returns "" because Package URL has no Chef type yet.
func (u *URLs) PURL(_, _ string) string {
	return ""
}
