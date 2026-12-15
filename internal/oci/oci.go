// Package oci provides a read-only registry client for repositories served
// by registries that implement the OCI Distribution Specification.
package oci

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/git-pkgs/purl"
	"github.com/git-pkgs/registries/client"
	"github.com/git-pkgs/registries/internal/core"
)

const (
	// DefaultURL is empty: the URL names the repository, so there is no
	// default.
	DefaultURL = ""
	ecosystem  = "oci"

	// maxManifestSize is the manifest size registries are expected to
	// accept; larger documents are refused rather than parsed.
	maxManifestSize = 4 << 20
	// fetchConcurrency bounds the manifests fetched at once.
	fetchConcurrency = 8
	// tagsPageSize is the n asked for on the first tags/list page; later
	// pages follow the registry's Link.
	tagsPageSize = 100
	// maxRedirects matches net/http's default.
	maxRedirects = 10
	// maxTags caps the tags one FetchVersions resolves, since each costs a
	// manifest request and the registry decides how many it lists.
	maxTags = 1000
	// maxListingBytes caps the manifest bytes one FetchVersions holds.
	maxListingBytes = 64 << 20
)

// Standard OCI annotation keys mapped to the shared types.
const (
	annotationCreated     = "org.opencontainers.image.created"
	annotationAuthors     = "org.opencontainers.image.authors"
	annotationURL         = "org.opencontainers.image.url"
	annotationSource      = "org.opencontainers.image.source"
	annotationVersion     = "org.opencontainers.image.version"
	annotationLicenses    = "org.opencontainers.image.licenses"
	annotationDescription = "org.opencontainers.image.description"
	annotationTitle       = "org.opencontainers.image.title"
)

var (
	// ErrInvalidConfig is returned when the URL does not name a registry
	// host and a repository.
	ErrInvalidConfig = errors.New("invalid OCI repository configuration")
	// ErrDigestMismatch is returned when a manifest's bytes do not match
	// its Docker-Content-Digest or the digest it was requested by.
	ErrDigestMismatch = errors.New("OCI manifest does not match its digest")
	// ErrUnexpectedMediaType is returned when a manifest is served with a
	// media type the client did not ask for, or declares another one.
	ErrUnexpectedMediaType = errors.New("unexpected OCI manifest media type")
	// ErrMalformed is returned for responses that cannot be read.
	ErrMalformed = errors.New("malformed OCI registry response")
	// ErrUnauthorized is returned when the registry's authentication
	// challenge cannot be answered.
	ErrUnauthorized = errors.New("OCI registry authorization failed")
	// ErrTokenService marks a failed request to a registry's token service.
	// The *HTTPError or *RateLimitError it wraps stays inspectable.
	ErrTokenService = errors.New("OCI token service request failed")
	// ErrTooLarge is returned when a repository lists more tags, or its
	// manifests add up to more bytes, than one listing will resolve.
	ErrTooLarge = errors.New("OCI repository is too large to list")
)

func init() {
	core.Register(ecosystem, DefaultURL, func(baseURL string, client *core.Client) core.Registry {
		return New(baseURL, client)
	})
}

// Registry reads one repository. The URL names the registry host and the
// repository path, with or without a scheme (https is assumed), as an oci
// PURL's repository_url does:
//
//	https://ghcr.io/acme/widget
//	registry.example.com:5000/team/app
//	docker.io/library/alpine
//
// A version is a manifest digest. Tags are mutable aliases: tags that
// resolve to one digest are one version, with every tag in its metadata,
// and no tag is chosen as the latest.
type Registry struct {
	baseURL    string // scheme://host the API is served from
	host       string // host of baseURL
	purlHost   string // host as configured, for repository_url
	repository string
	configErr  error
	client     *core.Client
	creds      *client.OCICredential
	urls       *URLs

	// tagLimit and byteLimit are maxTags and maxListingBytes; tests lower
	// them.
	tagLimit  int
	byteLimit int

	mu   sync.Mutex
	auth string // Authorization earned from the last challenge
}

func New(baseURL string, c *core.Client) *Registry {
	if c == nil {
		c = core.DefaultClient()
	}
	r := &Registry{client: registryClient(c), tagLimit: maxTags, byteLimit: maxListingBytes}
	r.configErr = r.configure(baseURL)
	if r.configErr == nil {
		for _, host := range []string{r.host, r.purlHost} {
			if cred, ok := c.OCICredentials[strings.ToLower(host)]; ok {
				r.creds = &cred
				break
			}
		}
	}
	r.urls = &URLs{registry: r}
	return r
}

// registryClient returns a copy of c whose transport notes each request's
// URL for fetch. While a request carries Authorization, its redirects must
// stay on the first request's scheme and host. net/http keeps the header on
// a redirect to another port, another scheme or a subdomain of the same
// hostname, so any of those is refused.
func registryClient(c *core.Client) *core.Client {
	if c.HTTPClient == nil {
		return c
	}
	hc := *c.HTTPClient
	hc.Transport = recordURL{next: hc.Transport}
	policy := hc.CheckRedirect
	hc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		first := via[0]
		sameOrigin := strings.EqualFold(req.URL.Scheme, first.URL.Scheme) && strings.EqualFold(req.URL.Host, first.URL.Host)
		if !sameOrigin && first.Header.Get("Authorization") != "" {
			return fmt.Errorf("%w: refusing a redirect from %s://%s to %s://%s with credentials",
				ErrUnauthorized, first.URL.Scheme, first.URL.Host, req.URL.Scheme, req.URL.Host)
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

type responseURLKey struct{}

// urlHolder receives the URL of each request made under its context. The
// last one is the URL that answered.
type urlHolder struct{ url *url.URL }

// recordURL stores each request's URL in the urlHolder its context
// carries, redirects included.
type recordURL struct{ next http.RoundTripper }

func (t recordURL) RoundTrip(req *http.Request) (*http.Response, error) {
	if holder, ok := req.Context().Value(responseURLKey{}).(*urlHolder); ok {
		holder.url = req.URL
	}
	next := t.next
	if next == nil {
		next = http.DefaultTransport
	}
	return next.RoundTrip(req)
}

func (r *Registry) configure(baseURL string) error {
	raw := strings.TrimSpace(baseURL)
	if raw != "" && !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	// Errors name the URL by scheme, host and path only: it may carry
	// credentials or a token.
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%w: the URL does not parse", ErrInvalidConfig)
	}
	if (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return fmt.Errorf("%w: %q is not an http or https registry URL", ErrInvalidConfig, safeURL(u))
	}
	if u.User != nil {
		return fmt.Errorf("%w: %q carries credentials; use WithOCICredentials", ErrInvalidConfig, safeURL(u))
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%w: %q has a query or fragment", ErrInvalidConfig, safeURL(u))
	}
	repository := strings.Trim(u.Path, "/")
	host := strings.ToLower(u.Host)
	r.purlHost = host
	// Docker Hub serves its API from registry-1.docker.io. It names an
	// official image library/<name>.
	if host == "docker.io" || host == "index.docker.io" {
		host = "registry-1.docker.io"
	}
	if host == "registry-1.docker.io" && repository != "" && !strings.Contains(repository, "/") {
		repository = "library/" + repository
	}
	if !isRepository(repository) {
		return fmt.Errorf("%w: %q names no repository", ErrInvalidConfig, safeURL(u))
	}
	r.baseURL = u.Scheme + "://" + host
	r.host = host
	r.repository = repository
	return nil
}

// safeURL is u without user info, query or fragment.
func safeURL(u *url.URL) string {
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String()
}

func (r *Registry) Ecosystem() string {
	return ecosystem
}

func (r *Registry) URLs() core.URLBuilder { //nolint:ireturn
	return r.urls
}

// checkName accepts the repository path, or its last segment, which is an
// oci PURL's name.
func (r *Registry) checkName(name string) error {
	if r.configErr != nil {
		return r.configErr
	}
	name = strings.ToLower(strings.Trim(name, "/"))
	if name == r.repository || name == lastSegment(r.repository) {
		return nil
	}
	if r.host == "registry-1.docker.io" && "library/"+name == r.repository {
		return nil
	}
	return &core.NotFoundError{Ecosystem: ecosystem, Name: name}
}

func (r *Registry) repoURL(suffix string) string {
	return r.baseURL + "/v2/" + r.repository + suffix
}

// listTags reads every page of the repository's tag list.
func (r *Registry) listTags(ctx context.Context) ([]string, error) {
	var tags []string
	seen := map[string]bool{}
	next := r.repoURL("/tags/list?n=" + strconv.Itoa(tagsPageSize))
	for page := 0; next != ""; page++ {
		if page >= core.MaxPages {
			return nil, fmt.Errorf("%w: %s tags/list", core.ErrTooManyPages, r.repository)
		}
		body, headers, pageURL, err := r.get(ctx, http.MethodGet, next, []string{"application/json"})
		if registryNotFound(err) {
			return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: r.repository}
		}
		if err != nil {
			return nil, err
		}
		var doc struct {
			Tags []string `json:"tags"`
		}
		if err := json.Unmarshal(body, &doc); err != nil {
			return nil, fmt.Errorf("%w: tags/list: %w", ErrMalformed, err)
		}
		for _, tag := range doc.Tags {
			if !isTag(tag) {
				return nil, fmt.Errorf("%w: tags/list lists tag %q", ErrMalformed, tag)
			}
			if !seen[tag] {
				seen[tag] = true
				tags = append(tags, tag)
			}
			if len(tags) > r.tagLimit {
				return nil, fmt.Errorf("%w: %s lists more than %d tags", ErrTooLarge, r.repository, r.tagLimit)
			}
		}
		if next, err = r.nextLink(pageURL, headers.Values("Link")); err != nil {
			return nil, err
		}
	}
	return tags, nil
}

// fetchManifest gets a manifest by tag or digest and checks it.
func (r *Registry) fetchManifest(ctx context.Context, ref string) (*fetched, error) {
	if !isTag(ref) && !isVerifiableDigest(ref) {
		return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: r.repository, Version: ref}
	}
	body, headers, _, err := r.get(ctx, http.MethodGet, r.repoURL("/manifests/"+ref), acceptManifest)
	if registryNotFound(err) {
		return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: r.repository, Version: ref}
	}
	if err != nil {
		return nil, err
	}
	if len(body) > maxManifestSize {
		return nil, fmt.Errorf("%w: %s manifest is %d bytes, over %d", ErrMalformed, ref, len(body), maxManifestSize)
	}
	return parseManifest(body, headers.Get("Content-Type"), headers.Get("Docker-Content-Digest"), ref)
}

// resolveTags finds each tag's manifest and groups the tags by digest, in
// the order their first tag is listed. Each tag is resolved with a HEAD,
// which Docker Hub does not count as a pull, then each distinct digest is
// fetched once. The GET by digest checks the bytes against the digest the
// HEAD returned. A tag whose HEAD gives no usable Docker-Content-Digest is
// fetched by tag, as is a tag whose digest is gone by the time of the GET.
// A tag deleted after the list was read is left out. Once
// the manifests add up to more than byteLimit the listing stops with
// ErrTooLarge.
func (r *Registry) resolveTags(ctx context.Context, tags []string) ([]*fetched, map[string][]string, error) {
	if len(tags) > r.tagLimit {
		return nil, nil, fmt.Errorf("%w: %s lists more than %d tags", ErrTooLarge, r.repository, r.tagLimit)
	}
	const gone = "-"
	digests := make([]string, len(tags))
	err := r.parallel(ctx, len(tags), func(ctx context.Context, i int) error {
		_, headers, _, err := r.get(ctx, http.MethodHead, r.repoURL("/manifests/"+tags[i]), acceptManifest)
		if registryNotFound(err) {
			digests[i] = gone
			return nil
		}
		if err != nil {
			return err
		}
		if d := headers.Get("Docker-Content-Digest"); isVerifiableDigest(d) {
			digests[i] = d
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}

	// One GET per distinct digest, plus one per tag the HEAD left unresolved.
	var refs []string
	queued := map[string]bool{}
	for i, d := range digests {
		ref := d
		switch d {
		case gone:
			continue
		case "":
			ref = tags[i]
		}
		if !queued[ref] {
			queued[ref] = true
			refs = append(refs, ref)
		}
	}
	var (
		mu    sync.Mutex
		total int
	)
	// fetch gets one manifest within the listing's byte budget. A 404 gives
	// nil and no error.
	fetch := func(ctx context.Context, ref string) (*fetched, error) {
		f, err := r.fetchManifest(ctx, ref)
		var notFound *core.NotFoundError
		if errors.As(err, &notFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		mu.Lock()
		total += f.size
		over := total > r.byteLimit
		mu.Unlock()
		if over {
			return nil, fmt.Errorf("%w: %s manifests exceed %d bytes", ErrTooLarge, r.repository, r.byteLimit)
		}
		return f, nil
	}
	results := make([]*fetched, len(refs))
	err = r.parallel(ctx, len(refs), func(ctx context.Context, i int) error {
		f, err := fetch(ctx, refs[i])
		results[i] = f
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	byRef := map[string]*fetched{}
	for i, f := range results {
		if f != nil {
			byRef[refs[i]] = f
		}
	}

	// A digest retired after its HEAD may leave the tag in place on another
	// digest: those tags are fetched by name.
	var retry []int
	for i, d := range digests {
		if d != gone && d != "" && byRef[d] == nil {
			retry = append(retry, i)
		}
	}
	retried := make([]*fetched, len(retry))
	err = r.parallel(ctx, len(retry), func(ctx context.Context, j int) error {
		f, err := fetch(ctx, tags[retry[j]])
		retried[j] = f
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	for j, i := range retry {
		if retried[j] != nil {
			digests[i] = ""
			byRef[tags[i]] = retried[j]
		}
	}

	var order []*fetched
	byDigest := map[string][]string{}
	for i, tag := range tags {
		ref := digests[i]
		if ref == "" {
			ref = tag
		}
		f := byRef[ref]
		if f == nil {
			continue
		}
		if _, ok := byDigest[f.digest]; !ok {
			order = append(order, f)
		}
		byDigest[f.digest] = append(byDigest[f.digest], tag)
	}
	return order, byDigest, nil
}

// parallel runs fn for 0 to n-1 on up to fetchConcurrency workers. The
// first error cancels the rest and is returned.
func (r *Registry) parallel(ctx context.Context, n int, fn func(context.Context, int) error) error {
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

func (r *Registry) FetchVersions(ctx context.Context, name string) ([]core.Version, error) {
	if err := r.checkName(name); err != nil {
		return nil, err
	}
	tags, err := r.listTags(ctx)
	if err != nil {
		return nil, err
	}
	manifests, byDigest, err := r.resolveTags(ctx, tags)
	if err != nil {
		return nil, err
	}
	versions := make([]core.Version, 0, len(manifests))
	for _, f := range manifests {
		versions = append(versions, version(f, byDigest[f.digest]))
	}
	return versions, nil
}

// FetchVersion reads one version by digest. A tag is accepted too: it
// returns the version the tag points at now.
func (r *Registry) FetchVersion(ctx context.Context, name, ref string) (*core.Version, error) {
	if err := r.checkName(name); err != nil {
		return nil, err
	}
	f, err := r.fetchManifest(ctx, ref)
	if err != nil {
		return nil, err
	}
	var tags []string
	if !isDigest(ref) {
		tags = []string{ref}
	}
	v := version(f, tags)
	return &v, nil
}

// FetchPackage reads every version so the package can carry the
// annotations they agree on; no tag is chosen as the latest.
func (r *Registry) FetchPackage(ctx context.Context, name string) (*core.Package, error) {
	versions, err := r.FetchVersions(ctx, name)
	if err != nil {
		return nil, err
	}
	var tags []string
	for _, v := range versions {
		if t, ok := v.Metadata["tags"].([]string); ok {
			tags = append(tags, t...)
		}
	}
	sort.Strings(tags)
	pkg := &core.Package{
		Name:        r.repository,
		Description: agreed(versions, annotationDescription),
		Homepage:    agreed(versions, annotationURL),
		Repository:  agreed(versions, annotationSource),
		Licenses:    agreed(versions, annotationLicenses),
		Metadata: map[string]any{
			"registry":   r.purlHost,
			"repository": r.repository,
			"tags":       tags,
		},
	}
	if authors := agreed(versions, annotationAuthors); authors != "" {
		pkg.Maintainers = []core.Maintainer{{Name: authors}}
	}
	return pkg, nil
}

// FetchDependencies returns none: descriptors link content, they do not
// declare package dependencies. They are in the version's metadata. The
// version is still looked up, so an unknown one is not found.
func (r *Registry) FetchDependencies(ctx context.Context, name, version string) ([]core.Dependency, error) {
	if err := r.checkName(name); err != nil {
		return nil, err
	}
	if _, err := r.fetchManifest(ctx, version); err != nil {
		return nil, err
	}
	return nil, nil
}

// FetchMaintainers returns the authors annotation the versions agree on,
// as one unstructured name.
func (r *Registry) FetchMaintainers(ctx context.Context, name string) ([]core.Maintainer, error) {
	pkg, err := r.FetchPackage(ctx, name)
	if err != nil {
		return nil, err
	}
	return pkg.Maintainers, nil
}

// version maps a checked manifest to a Version.
func version(f *fetched, tags []string) core.Version {
	m := f.manifest
	meta := map[string]any{"mediaType": f.mediaType}
	if len(tags) > 0 {
		sorted := append([]string(nil), tags...)
		sort.Strings(sorted)
		meta["tags"] = sorted
	}
	if m.ArtifactType != "" {
		meta["artifactType"] = m.ArtifactType
	}
	if len(m.Annotations) > 0 {
		meta["annotations"] = copyAnnotations(m.Annotations)
	}
	if m.Subject != nil {
		meta["subject"] = m.Subject.toMap()
	}
	if m.Config != nil {
		meta["config"] = m.Config.toMap()
	}
	if len(m.Layers) > 0 {
		meta["layers"] = descriptorMaps(m.Layers)
	}
	if len(m.Manifests) > 0 {
		meta["manifests"] = descriptorMaps(m.Manifests)
	}
	for key, field := range map[string]string{
		annotationVersion:     "version",
		annotationTitle:       "title",
		annotationDescription: "description",
		annotationURL:         "url",
		annotationSource:      "source",
		annotationAuthors:     "authors",
	} {
		if value := m.Annotations[key]; value != "" {
			meta[field] = value
		}
	}
	v := core.Version{
		Number:    f.digest,
		Integrity: integrity(f.digest),
		Licenses:  m.Annotations[annotationLicenses],
		Metadata:  meta,
	}
	if created := m.Annotations[annotationCreated]; created != "" {
		if t, err := time.Parse(time.RFC3339, created); err == nil {
			v.PublishedAt = t
		}
	}
	return v
}

// agreed returns an annotation's value when every version that sets it
// sets the same value. It returns "" otherwise.
func agreed(versions []core.Version, key string) string {
	value := ""
	for _, v := range versions {
		annotations, _ := v.Metadata["annotations"].(map[string]string)
		got := annotations[key]
		if got == "" {
			continue
		}
		if value != "" && got != value {
			return ""
		}
		value = got
	}
	return value
}

func lastSegment(repository string) string {
	return repository[strings.LastIndex(repository, "/")+1:]
}

type URLs struct {
	registry *Registry
}

// Registry returns the manifest URL for a version, or "" without one.
func (u *URLs) Registry(name, version string) string {
	if u.registry.configErr != nil || version == "" {
		return ""
	}
	return u.registry.repoURL("/manifests/" + version)
}

// Download returns "": a version is a manifest, not a single file.
func (u *URLs) Download(name, version string) string {
	return ""
}

func (u *URLs) Documentation(name, version string) string {
	return ""
}

// PURL returns pkg:oci/<name>@<digest>?repository_url=<host>/<repository>.
func (u *URLs) PURL(name, version string) string {
	r := u.registry
	if r.configErr != nil {
		return purl.New(ecosystem, "", lastSegment(strings.Trim(name, "/")), version, nil).String()
	}
	// https is left implicit, as in the PURL spec's examples. http is kept,
	// or the PURL would read back as https.
	repositoryURL := r.purlHost + "/" + r.repository
	if strings.HasPrefix(r.baseURL, "http://") {
		repositoryURL = "http://" + repositoryURL
	}
	qualifiers := map[string]string{"repository_url": repositoryURL}
	return purl.New(ecosystem, "", lastSegment(r.repository), version, qualifiers).String()
}
