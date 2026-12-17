// Package chef provides a registry client for Chef Supermarket.
package chef

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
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
	maxRedirects     = 10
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
	// versionClient is client with redirects held to the origins a version
	// URL may be on.
	versionClient *core.Client
	urls          *URLs

	mu       sync.Mutex
	universe map[string]map[string]universeEntry
	loading  *universeLoad
}

// universeLoad is a universe download in progress. done is closed once err
// is set.
type universeLoad struct {
	done chan struct{}
	err  error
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
	r.versionClient = r.redirectGuard(client)
	r.urls = &URLs{baseURL: baseURL}
	return r
}

type listingKey struct{}

// redirectGuard copies client so that a version request is only redirected
// to the registry's origin or the one that served its listing, which the
// request context carries. The caller's transport adds credentials to every
// request it sends, so a redirect elsewhere is refused rather than sent. A
// redirect policy of the caller's own still applies after this check.
func (r *Registry) redirectGuard(c *core.Client) *core.Client {
	hc := http.Client{}
	if c.HTTPClient != nil {
		hc = *c.HTTPClient
	}
	policy := hc.CheckRedirect
	hc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		listing, _ := req.Context().Value(listingKey{}).(*url.URL)
		if (r.base == nil || !sameOrigin(req.URL, r.base)) && (listing == nil || !sameOrigin(req.URL, listing)) {
			return fmt.Errorf("chef: refusing a redirect from %s to %s outside the registry",
				via[len(via)-1].URL.Redacted(), req.URL.Redacted())
		}
		if policy != nil {
			return policy(req, via)
		}
		if len(via) >= maxRedirects {
			return fmt.Errorf("stopped after %d redirects", maxRedirects)
		}
		return nil
	}
	copied := *c
	copied.HTTPClient = &hc
	return &copied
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
	url     *url.URL
	listing *url.URL // the cookbook document's URL
	number  string   // "" when the URL doesn't end in /versions/{version}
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
		refs = append(refs, versionRef{url: u, listing: docURL, number: versionFromURL(u)})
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
		doc, err := r.fetchVersionDoc(ctx, refs[i])
		if err != nil && !isNotFound(err) {
			return err
		}
		if v := toVersion(refs[i], doc, cb.Deprecated); v != nil {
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
	cb, ref, doc, err := r.lookupVersion(ctx, name, version)
	if err != nil {
		return nil, err
	}
	return toVersion(ref, doc, cb.Deprecated), nil
}

// lookupVersion finds the listed version published as version and reads
// its document. doc is nil when a URL naming that exact version is listed
// but its document is not found.
//
// Supermarket lists each version at a URL whose last segment is the version
// string itself (CookbookVersion#to_param). Its version route accepts only
// digits, dots, hyphens and underscores, reading underscores as dots. So a
// listed URL names its version exactly or with underscores for dots. No
// other listed document can publish the version asked for. Reading only
// those keeps a lookup of a missing version from reading every document.
//
// A URL that names the version exactly is read first, unless its document
// publishes another version, as 1_0_0 publishes 1.0.0. Then URLs naming it
// with underscores are candidates, as are ones that name no version. Each
// is confirmed by the version its document publishes.
func (r *Registry) lookupVersion(ctx context.Context, name, version string) (*cookbookResponse, versionRef, *versionResponse, error) {
	notFound := &core.NotFoundError{Ecosystem: ecosystem, Name: name, Version: version}
	cb, docURL, err := r.fetchCookbook(ctx, name)
	if err != nil {
		return nil, versionRef{}, nil, err
	}
	refs, err := r.versionRefs(cb, docURL)
	if err != nil {
		return nil, versionRef{}, nil, err
	}

	for _, ref := range refs {
		if ref.number != version {
			continue
		}
		doc, err := r.fetchVersionDoc(ctx, ref)
		if err != nil && !isNotFound(err) {
			return nil, versionRef{}, nil, err
		}
		if doc == nil || doc.Version == "" || doc.Version == version {
			return cb, ref, doc, nil
		}
	}

	for _, ref := range refs {
		if ref.number != "" && strings.ReplaceAll(ref.number, "_", ".") != version {
			continue
		}
		doc, err := r.fetchVersionDoc(ctx, ref)
		if isNotFound(err) {
			continue
		}
		if err != nil {
			return nil, versionRef{}, nil, err
		}
		if doc.Version == version {
			return cb, ref, doc, nil
		}
	}
	return nil, versionRef{}, nil, notFound
}

// toVersion builds a version from its document. A nil document, one that
// was not found, gives the number from the URL alone, or nil when the URL
// names none.
func toVersion(ref versionRef, doc *versionResponse, deprecated bool) *core.Version {
	if doc == nil {
		if ref.number == "" {
			return nil
		}
		v := &core.Version{Number: ref.number, Metadata: map[string]any{"url": ref.url.String()}}
		if deprecated {
			v.Status = core.StatusDeprecated
		}
		return v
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
	return v
}

func (r *Registry) fetchVersionDoc(ctx context.Context, ref versionRef) (*versionResponse, error) {
	var doc versionResponse
	ctx = context.WithValue(ctx, listingKey{}, ref.listing)
	if err := r.versionClient.GetJSON(ctx, ref.url.String(), &doc); err != nil {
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

	cb, _, doc, err := r.lookupVersion(ctx, name, version)
	if err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name, Version: version}
	}
	// A redirect can serve another spelling of the name, as Supermarket
	// matches names without regard to case.
	if cb.Name != "" {
		name = cb.Name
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

// loadUniverse returns the universe, downloading it if no other call is.
// A call waiting on another's download returns when its own context ends.
// A failed download is not cached: the next call tries again, as does a
// waiter whose download was abandoned by its caller's context.
func (r *Registry) loadUniverse(ctx context.Context) (map[string]map[string]universeEntry, error) {
	if r.baseErr != nil {
		return nil, r.baseErr
	}
	for {
		r.mu.Lock()
		if r.universe != nil {
			universe := r.universe
			r.mu.Unlock()
			return universe, nil
		}
		if load := r.loading; load != nil {
			r.mu.Unlock()
			select {
			case <-load.done:
				if load.err != nil && !isContextError(load.err) {
					return nil, load.err
				}
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		load := &universeLoad{done: make(chan struct{})}
		r.loading = load
		r.mu.Unlock()

		universe, err := r.fetchUniverse(ctx)
		r.mu.Lock()
		r.loading = nil
		if err == nil {
			r.universe = universe
		}
		load.err = err
		r.mu.Unlock()
		close(load.done)
		return universe, err
	}
}

func isContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// fetchUniverse reads /universe. The body is limited by the client's
// MaxStreamSize: a larger one fails with ErrResponseTooLarge while a
// truncated one fails to decode, so a partial graph is never returned.
func (r *Registry) fetchUniverse(ctx context.Context) (map[string]map[string]universeEntry, error) {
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
