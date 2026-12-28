// Package vagrant provides a registry client for Vagrant Cloud, compatible
// servers and self-hosted box catalogs.
package vagrant

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/git-pkgs/registries/client"
	"github.com/git-pkgs/registries/internal/core"
	"github.com/git-pkgs/vers"
)

const (
	DefaultURL = "https://vagrantcloud.com"
	ecosystem  = "vagrant"

	// versionScheme is how Vagrant compares versions, as Gem::Version.
	versionScheme = "gem"

	statusActive  = "active"
	statusRevoked = "revoked"

	// unknownArchitecture is what Vagrant Cloud reports for a box uploaded
	// without an architecture.
	unknownArchitecture = "unknown"
)

func init() {
	core.Register(ecosystem, DefaultURL, func(baseURL string, client *core.Client) core.Registry {
		return New(baseURL, client)
	})
}

// Registry reads boxes from a server, or one box from the exact URL of its
// catalog.
type Registry struct {
	baseURL string // without a trailing slash for a server
	baseErr error
	exact   bool // baseURL is a catalog
	client  *core.Client
	urls    *URLs
}

// New takes a server such as https://vagrantcloud.com or the exact URL of a
// box catalog. A URL with a path or query is a catalog, whatever its
// extension, unless the path ends in a slash: that is a server under a path.
func New(baseURL string, client *core.Client) *Registry {
	if baseURL == "" {
		baseURL = DefaultURL
	}
	if client == nil {
		client = core.DefaultClient()
	}
	r := &Registry{baseURL: baseURL, client: client, urls: &URLs{}}
	u, err := url.Parse(baseURL)
	switch {
	case err != nil || !isWeb(u):
		// The URL is left out as it may hold credentials.
		r.baseErr = errors.New("vagrant: registry URL is not an absolute HTTP URL")
	case u.RawQuery != "" || (u.Path != "" && !strings.HasSuffix(u.Path, "/")):
		r.exact = true
	default:
		r.baseURL = strings.TrimRight(baseURL, "/")
		r.urls.serverURL = strings.TrimRight(withoutCredentials(u), "/")
	}
	return r
}

func isWeb(u *url.URL) bool {
	return (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
}

func (r *Registry) Ecosystem() string {
	return ecosystem
}

func (r *Registry) URLs() core.URLBuilder { //nolint:ireturn
	return r.urls
}

// boxResponse is a box from either API endpoint or a self-hosted catalog. A
// catalog puts the full name in name, where the box endpoint has it in tag.
type boxResponse struct {
	Tag                 string            `json:"tag"`
	Name                string            `json:"name"`
	Description         string            `json:"description"`
	ShortDescription    string            `json:"short_description"`
	DescriptionMarkdown string            `json:"description_markdown"`
	Private             *bool             `json:"private"`
	Downloads           json.RawMessage   `json:"downloads"` // a string on Vagrant Cloud
	CreatedAt           string            `json:"created_at"`
	UpdatedAt           string            `json:"updated_at"`
	Versions            []versionResponse `json:"versions"`
}

type versionResponse struct {
	Version             string             `json:"version"`
	Status              string             `json:"status"`
	Description         string             `json:"description"`
	DescriptionMarkdown string             `json:"description_markdown"`
	CreatedAt           string             `json:"created_at"`
	UpdatedAt           string             `json:"updated_at"`
	Providers           []providerResponse `json:"providers"`
}

// providerResponse leaves out hosted_token, which is a credential.
type providerResponse struct {
	Name                string `json:"name"`
	URL                 string `json:"url"`          // in a catalog
	DownloadURL         string `json:"download_url"` // from the box endpoint
	OriginalURL         string `json:"original_url"`
	Checksum            string `json:"checksum"`
	ChecksumType        string `json:"checksum_type"`
	Architecture        string `json:"architecture"`
	DefaultArchitecture *bool  `json:"default_architecture"`
	Hosted              *bool  `json:"hosted"`
	CreatedAt           string `json:"created_at"`
	UpdatedAt           string `json:"updated_at"`
}

func (b *boxResponse) fullName() string {
	return firstOf(b.Tag, b.Name)
}

func firstOf(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// splitName splits owner/box, refusing names that would change the path of a
// request.
func splitName(name string) (owner, box string, ok bool) {
	owner, box, ok = strings.Cut(name, "/")
	return owner, box, ok && isSegment(owner) && isSegment(box)
}

func isSegment(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.Contains(s, "/")
}

func isNotFound(err error) bool {
	var httpErr *core.HTTPError
	return errors.As(err, &httpErr) && httpErr.IsNotFound()
}

// fetchBox reads a box from the exact catalog, or from a server's box endpoint
// with its catalog endpoint as the fallback. Only the first has timestamps.
func (r *Registry) fetchBox(ctx context.Context, name string) (*boxResponse, error) {
	if r.baseErr != nil {
		return nil, r.baseErr
	}
	notFound := &core.NotFoundError{Ecosystem: ecosystem, Name: name}
	locations := []string{r.baseURL}
	if !r.exact {
		owner, box, ok := splitName(name)
		if !ok {
			return nil, notFound
		}
		escaped := url.PathEscape(owner) + "/" + url.PathEscape(box)
		locations = []string{r.baseURL + "/api/v2/box/" + escaped, r.baseURL + "/api/v2/vagrant/" + escaped}
	}

	for _, location := range locations {
		var box boxResponse
		err := r.client.GetJSON(ctx, location, &box)
		if isNotFound(err) {
			continue
		}
		if err != nil {
			return nil, cleanError(err, location)
		}
		if box.fullName() == "" && box.Versions == nil {
			return nil, fmt.Errorf("vagrant: response for %s is not a box catalog", name)
		}
		// Vagrant also refuses a catalog that is for another box.
		if r.exact && box.fullName() != "" && box.fullName() != name {
			return nil, notFound
		}
		return &box, nil
	}
	return nil, notFound
}

func (r *Registry) FetchPackage(ctx context.Context, name string) (*core.Package, error) {
	box, err := r.fetchBox(ctx, name)
	if err != nil {
		return nil, err
	}
	pkg := &core.Package{
		Name:          firstOf(box.fullName(), name),
		Description:   firstOf(box.ShortDescription, box.Description, box.DescriptionMarkdown),
		LatestVersion: latestVersion(box.Versions),
		Metadata:      map[string]any{},
	}
	if owner, _, ok := splitName(pkg.Name); ok {
		pkg.Namespace = owner
	}
	pkg.Homepage = r.urls.Registry(pkg.Name, "")
	setString(pkg.Metadata, "created_at", box.CreatedAt)
	setString(pkg.Metadata, "updated_at", box.UpdatedAt)
	if box.Private != nil {
		pkg.Metadata["private"] = *box.Private
	}
	if n, err := strconv.ParseInt(strings.Trim(string(box.Downloads), `"`), 10, 64); err == nil {
		pkg.Metadata["downloads"] = n
	}
	return pkg, nil
}

// latestVersion returns the highest active version, or "" if there is none.
// Self-hosted catalogs have no status: all their versions are active.
func latestVersion(versions []versionResponse) string {
	latest := ""
	for _, v := range versions {
		if v.Status != "" && v.Status != statusActive {
			continue
		}
		if latest == "" || vers.CompareWithScheme(v.Version, latest, versionScheme) > 0 {
			latest = v.Version
		}
	}
	return latest
}

func setString(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}

// FetchVersions returns every version, newest first.
func (r *Registry) FetchVersions(ctx context.Context, name string) ([]core.Version, error) {
	box, err := r.fetchBox(ctx, name)
	if err != nil {
		return nil, err
	}
	versions := make([]core.Version, 0, len(box.Versions))
	for _, v := range box.Versions {
		versions = append(versions, toVersion(v))
	}
	sort.SliceStable(versions, func(i, j int) bool {
		return vers.CompareWithScheme(versions[i].Number, versions[j].Number, versionScheme) > 0
	})
	return versions, nil
}

// FetchVersion returns one version.
func (r *Registry) FetchVersion(ctx context.Context, name, version string) (*core.Version, error) {
	box, err := r.fetchBox(ctx, name)
	if err != nil {
		return nil, err
	}
	for _, v := range box.Versions {
		if v.Version == version {
			found := toVersion(v)
			return &found, nil
		}
	}
	return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name, Version: version}
}

// toVersion keeps every provider in the metadata. Integrity and Artifacts are
// set only for a version with one provider, since nothing says which of
// several a caller wants and fetch.Resolver would take the first.
func toVersion(v versionResponse) core.Version {
	version := core.Version{Number: v.Version, Metadata: map[string]any{}}
	switch v.Status {
	case "", statusActive:
	case statusRevoked:
		version.Status = core.StatusYanked
	default:
		// Any status, such as unreleased, keeps a version from being selected
		// as the latest.
		version.Status = core.VersionStatus(v.Status)
	}
	if t, err := time.Parse(time.RFC3339, v.CreatedAt); err == nil {
		version.PublishedAt = t
	}
	setString(version.Metadata, "status", v.Status)
	setString(version.Metadata, "description", firstOf(v.DescriptionMarkdown, v.Description))
	setString(version.Metadata, "updated_at", v.UpdatedAt)

	providers := make([]map[string]any, 0, len(v.Providers))
	for _, p := range v.Providers {
		providers = append(providers, p.metadata())
	}
	version.Metadata["providers"] = providers

	if len(v.Providers) == 1 {
		version.Integrity = v.Providers[0].integrity()
		version.Artifacts = v.Providers[0].artifacts()
	}
	return version
}

func (p providerResponse) metadata() map[string]any {
	m := map[string]any{"provider": p.Name, "architecture": p.architecture()}
	// Vagrant treats a missing default_architecture, as in a legacy catalog,
	// differently from false.
	if p.DefaultArchitecture != nil {
		m["default_architecture"] = *p.DefaultArchitecture
	}
	if p.Hosted != nil {
		m["hosted"] = *p.Hosted
	}
	setString(m, "url", p.boxURL())
	setString(m, "original_url", cleanURL(p.OriginalURL))
	setString(m, "checksum", p.Checksum)
	setString(m, "checksum_type", p.ChecksumType)
	setString(m, "integrity", p.integrity())
	setString(m, "created_at", p.CreatedAt)
	setString(m, "updated_at", p.UpdatedAt)
	return m
}

func (p providerResponse) architecture() string {
	return firstOf(p.Architecture, unknownArchitecture)
}

func (p providerResponse) boxURL() string {
	return cleanURL(firstOf(p.DownloadURL, p.URL))
}

// artifacts is empty for a URL that can't be downloaded, such as a file URL in
// a catalog kept on disk. The arch qualifier is set even when unknown because
// Vagrant doesn't give such a box to a request for a particular architecture.
func (p providerResponse) artifacts() []core.Artifact {
	u, err := url.Parse(p.boxURL())
	if err != nil || !isWeb(u) {
		return nil
	}
	artifact := core.Artifact{
		URL:       p.boxURL(),
		Integrity: p.integrity(),
		Metadata:  map[string]any{"provider": p.Name, "arch": p.architecture()},
	}
	if name := path.Base(u.Path); isSegment(name) {
		artifact.Filename = name
	}
	return []core.Artifact{artifact}
}

// integrity returns algorithm-hex, or "" unless the checksum is a valid one of
// a type Vagrant knows.
func (p providerResponse) integrity() string {
	sizes := map[string]int{"md5": 16, "sha1": 20, "sha256": 32, "sha384": 48, "sha512": 64}
	algorithm := strings.ToLower(p.ChecksumType)
	sum, err := hex.DecodeString(strings.TrimSpace(p.Checksum))
	if err != nil || len(sum) == 0 || len(sum) != sizes[algorithm] {
		return ""
	}
	return algorithm + "-" + hex.EncodeToString(sum)
}

// cleanError drops the credentials in the URLs that request errors name, keeping
// the type of the error. location is the URL requested.
func cleanError(err error, location string) error {
	var httpErr *core.HTTPError
	var urlErr *url.Error
	switch {
	case errors.As(err, &httpErr):
		cleaned := *httpErr
		cleaned.URL = cleanURL(httpErr.URL)
		return &cleaned
	case errors.As(err, &urlErr):
		cleaned := *urlErr
		cleaned.URL = cleanURL(urlErr.URL)
		return &cleaned
	case errors.Is(err, client.ErrResponseTooLarge):
		return fmt.Errorf("%w: %s", client.ErrResponseTooLarge, cleanURL(location))
	}
	return err
}

// cleanURL drops credentials a catalog puts in its URLs. It returns "" for a
// malformed URL, whose credentials can't be told apart.
func cleanURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return withoutCredentials(u)
}

// withoutCredentials returns u without user info or the access_token parameter
// Vagrant Cloud takes.
func withoutCredentials(u *url.URL) string {
	clean := *u
	clean.User = nil
	if u.RawQuery != "" {
		var kept []string
		for param := range strings.SplitSeq(u.RawQuery, "&") {
			key, _, _ := strings.Cut(param, "=")
			if key, err := url.QueryUnescape(key); err != nil || key != "access_token" {
				kept = append(kept, param)
			}
		}
		clean.RawQuery = strings.Join(kept, "&")
	}
	return clean.String()
}

// FetchDependencies returns none: boxes do not declare any.
func (r *Registry) FetchDependencies(_ context.Context, _, _ string) ([]core.Dependency, error) {
	return nil, nil
}

// FetchMaintainers returns none: neither format names any.
func (r *Registry) FetchMaintainers(_ context.Context, _ string) ([]core.Maintainer, error) {
	return nil, nil
}

// URLs builds web page URLs on a server. A catalog given by its exact URL has
// no pages.
type URLs struct {
	serverURL string // without credentials, "" for a catalog
}

func (u *URLs) Registry(name, version string) string {
	owner, box, ok := splitName(name)
	if !ok || u.serverURL == "" {
		return ""
	}
	page := u.serverURL + "/" + url.PathEscape(owner)
	if version == "" {
		return page + "/" + url.PathEscape(box)
	}
	return page + "/boxes/" + url.PathEscape(box) + "/versions/" + url.PathEscape(version)
}

// Download returns "": a box file also depends on the provider and
// architecture.
func (u *URLs) Download(_, _ string) string {
	return ""
}

func (u *URLs) Documentation(name, version string) string {
	return u.Registry(name, version)
}

// PURL returns "" because Package URL has no Vagrant type yet.
func (u *URLs) PURL(_, _ string) string {
	return ""
}
