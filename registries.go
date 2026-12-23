// Package registries provides clients for fetching package metadata from registry APIs.
//
// The package supports multiple ecosystems (npm, PyPI, Cargo, RubyGems, Go modules)
// with a unified interface for fetching package information, versions, dependencies,
// and maintainers.
//
// Basic usage:
//
//	import (
//		"context"
//		"github.com/git-pkgs/registries"
//		_ "github.com/git-pkgs/registries/internal/cargo"
//	)
//
//	client := registries.DefaultClient()
//	reg, err := registries.New("cargo", "", client)
//	if err != nil {
//		log.Fatal(err)
//	}
//
//	pkg, err := reg.FetchPackage(context.Background(), "serde")
//	if err != nil {
//		log.Fatal(err)
//	}
//	fmt.Println(pkg.Name, pkg.Repository)
//
// To automatically import all supported ecosystems, use the imports subpackage:
//
//	import (
//		"github.com/git-pkgs/registries"
//		_ "github.com/git-pkgs/registries/all"
//	)
package registries

import (
	"context"

	"github.com/git-pkgs/purl"
	"github.com/git-pkgs/registries/client"
	"github.com/git-pkgs/registries/internal/core"
	"github.com/git-pkgs/registries/internal/npm"
	"github.com/git-pkgs/registries/internal/oci"
)

// Re-export types from internal/core
type (
	// Registry is the interface implemented by all ecosystem registry clients.
	Registry = core.Registry

	// Package represents metadata about a package from a registry.
	Package = core.Package

	// Version represents a specific version of a package.
	Version = core.Version

	// Artifact describes one file published for a package version.
	Artifact = core.Artifact

	// Dependency represents a package dependency.
	Dependency = core.Dependency

	// AttestationRef points at the evidence a registry advertises for one
	// published file.
	AttestationRef = core.AttestationRef

	// AttestationEvidence is the response behind an AttestationRef.
	AttestationEvidence = core.AttestationEvidence

	// AttestationDiscoverer is implemented by registries that can list the
	// attestation references for each file of a version.
	AttestationDiscoverer = core.AttestationDiscoverer

	// Maintainer represents a package maintainer.
	Maintainer = core.Maintainer

	// Scope indicates when a dependency is required.
	Scope = core.Scope

	// VersionStatus represents the status of a package version.
	VersionStatus = core.VersionStatus
)

// Re-export types from client
type (
	// Client is an HTTP client with retry logic for registry APIs.
	Client = client.Client

	// URLBuilder constructs URLs for a registry.
	URLBuilder = client.URLBuilder

	// RateLimiter controls request pacing.
	RateLimiter = client.RateLimiter
)

// Re-export constants
const (
	Runtime     = core.Runtime
	Development = core.Development
	Test        = core.Test
	Build       = core.Build
	Optional    = core.Optional

	StatusNone       = core.StatusNone
	StatusYanked     = core.StatusYanked
	StatusDeprecated = core.StatusDeprecated
	StatusRetracted  = core.StatusRetracted
)

// Attestation reference kinds.
const (
	AttestationKindNPM  = core.AttestationKindNPM
	AttestationKindPyPI = core.AttestationKindPyPI
)

// ErrAttestationsUnsupported is returned when an ecosystem has no per-file
// attestation discovery. A registry that supports discovery but advertises
// nothing returns an empty slice and a nil error instead.
var ErrAttestationsUnsupported = core.ErrAttestationsUnsupported

// Re-export errors
var (
	ErrNotFound = client.ErrNotFound
	// ErrResponseTooLarge is returned when a response body exceeds the client limit.
	ErrResponseTooLarge = client.ErrResponseTooLarge
	// ErrTooManyPages is returned when a paginated version listing does not end.
	ErrTooManyPages = core.ErrTooManyPages
	// ErrTooLarge is returned when an OCI repository lists more tags, or
	// its manifests add up to more bytes, than one listing resolves.
	ErrTooLarge = oci.ErrTooLarge
	// ErrTokenService wraps a failed request to an OCI registry's token
	// service. The *HTTPError or *RateLimitError it wraps stays inspectable.
	ErrTokenService = oci.ErrTokenService
)

// Error types
type (
	HTTPError      = client.HTTPError
	NotFoundError  = client.NotFoundError
	RateLimitError = client.RateLimitError
)

// New creates a new registry for the given ecosystem.
// If baseURL is empty, the default registry URL is used.
// If client is nil, DefaultClient() is used.
//
// Supported ecosystems: "cargo", "npm", "gem", "pypi", "golang"
func New(ecosystem string, baseURL string, c *Client) (Registry, error) { //nolint:ireturn
	return core.New(ecosystem, baseURL, c)
}

// DefaultClient returns a client with sensible defaults:
// - 30s timeout
// - 5 retries with exponential backoff
// - Retry on 429 and 5xx responses
func DefaultClient() *Client {
	return client.DefaultClient()
}

// NewClient creates a new client with the given options.
func NewClient(opts ...Option) *Client {
	return client.NewClient(opts...)
}

// Option configures a Client.
type Option = client.Option

// WithTimeout sets the HTTP client timeout.
var WithTimeout = client.WithTimeout

// WithMaxRetries sets the maximum number of retries.
var WithMaxRetries = client.WithMaxRetries

// WithHTTPClient swaps in a caller-supplied HTTP client.
var WithHTTPClient = client.WithHTTPClient

// WithTransport replaces the underlying HTTP transport.
var WithTransport = client.WithTransport

// WithSafeHTTP applies protections for requests to untrusted hosts.
var WithSafeHTTP = client.WithSafeHTTP

// WithMaxResponseSize sets the limit for buffered response bodies.
var WithMaxResponseSize = client.WithMaxResponseSize

// WithMaxStreamSize sets the limit for streamed response bodies.
var WithMaxStreamSize = client.WithMaxStreamSize

// WithDebianKeyring makes a Debian archive's Release files be checked
// against an OpenPGP keyring.
var WithDebianKeyring = client.WithDebianKeyring

// WithOCICredentials sets the credentials for an OCI registry host.
var WithOCICredentials = client.WithOCICredentials

// SupportedEcosystems returns all registered ecosystem types.
// Note: ecosystems must be imported to be registered.
func SupportedEcosystems() []string {
	return core.SupportedEcosystems()
}

// BuildURLs returns a map of all non-empty URLs for a package.
// Keys are "registry", "download", "docs", and "purl".
func BuildURLs(urls URLBuilder, name, version string) map[string]string {
	return client.BuildURLs(urls, name, version)
}

// DefaultURL returns the default registry URL for an ecosystem.
func DefaultURL(ecosystem string) string {
	return core.DefaultURL(ecosystem)
}

// PURL represents a parsed Package URL.
type PURL = purl.PURL

// ParsePURL parses a Package URL string into its components.
// Supports both package PURLs (pkg:cargo/serde) and version PURLs (pkg:cargo/serde@1.0.0).
func ParsePURL(purlStr string) (*PURL, error) {
	return purl.Parse(purlStr)
}

// NewFromPURL creates a registry client from a PURL and returns the parsed components.
// Returns the registry, full package name, and version (empty if not in PURL).
func NewFromPURL(purl string, c *Client) (Registry, string, string, error) { //nolint:ireturn
	return core.NewFromPURL(purl, c)
}

// FetchPackageFromPURL fetches package metadata using a PURL.
func FetchPackageFromPURL(ctx context.Context, purl string, c *Client) (*Package, error) {
	return core.FetchPackageFromPURL(ctx, purl, c)
}

// FetchVersionFromPURL fetches a specific version's metadata using a PURL.
// Returns an error if the PURL doesn't include a version.
func FetchVersionFromPURL(ctx context.Context, purl string, c *Client) (*Version, error) {
	return core.FetchVersionFromPURL(ctx, purl, c)
}

// DiscoverAttestationsFromPURL lists the attestation references a registry
// advertises for the files of a versioned PURL. It only reads references:
// call FetchAttestation to download the evidence, and verify it separately.
// Evidence can be added after a file is published, so call it again to refresh.
// It returns ErrAttestationsUnsupported for ecosystems without discovery.
func DiscoverAttestationsFromPURL(ctx context.Context, purl string, c *Client) ([]AttestationRef, error) {
	return core.DiscoverAttestationsFromPURL(ctx, purl, c)
}

// FetchAttestation downloads the evidence behind ref through c and keeps every
// returned attestation plus the raw response. It does not verify anything.
func FetchAttestation(ctx context.Context, ref AttestationRef, c *Client) (*AttestationEvidence, error) {
	return core.FetchAttestation(ctx, ref, c)
}

// FetchDependenciesFromPURL fetches dependencies for a specific version using a PURL.
// Returns an error if the PURL doesn't include a version.
func FetchDependenciesFromPURL(ctx context.Context, purl string, c *Client) ([]Dependency, error) {
	return core.FetchDependenciesFromPURL(ctx, purl, c)
}

// FetchMaintainersFromPURL fetches maintainer information using a PURL.
func FetchMaintainersFromPURL(ctx context.Context, purl string, c *Client) ([]Maintainer, error) {
	return core.FetchMaintainersFromPURL(ctx, purl, c)
}

// FetchLatestVersion returns the registry-advertised latest version when
// available. Otherwise it selects the latest active version by publication
// time, falling back to ecosystem version ordering when timestamps are absent.
// It returns nil when the registry reports no active versions.
// If fetching versions fails after an advertised version is found, it returns
// that version without metadata and suppresses the versions error.
func FetchLatestVersion(ctx context.Context, reg Registry, name string) (*Version, error) {
	return core.FetchLatestVersion(ctx, reg, name)
}

// SelectLatestVersion applies the shared latest-release policy to versions.
// An advertised version takes precedence regardless of status; otherwise see
// FetchLatestVersion for the selection order. The input slice is not modified.
func SelectLatestVersion(versions []Version, ecosystem, advertised string) *Version {
	return core.SelectLatestVersion(versions, ecosystem, advertised)
}

// FetchLatestVersionFromPURL returns the latest version for a PURL using the
// shared latest-release policy.
func FetchLatestVersionFromPURL(ctx context.Context, purl string, c *Client) (*Version, error) {
	return core.FetchLatestVersionFromPURL(ctx, purl, c)
}

// BulkFetchPackages fetches package metadata for multiple PURLs in parallel.
// Individual fetch errors are silently ignored - those PURLs are omitted from results.
// Returns a map of PURL to Package.
func BulkFetchPackages(ctx context.Context, purls []string, c *Client) map[string]*Package {
	return core.BulkFetchPackages(ctx, purls, c)
}

// BulkFetchPackagesWithConcurrency fetches packages with a custom concurrency limit.
func BulkFetchPackagesWithConcurrency(ctx context.Context, purls []string, c *Client, concurrency int) map[string]*Package {
	return core.BulkFetchPackagesWithConcurrency(ctx, purls, c, concurrency)
}

// BulkFetchVersions fetches version metadata for multiple versioned PURLs in parallel.
// PURLs without versions are silently skipped.
// Individual fetch errors are silently ignored - those PURLs are omitted from results.
// Returns a map of PURL to Version.
func BulkFetchVersions(ctx context.Context, purls []string, c *Client) map[string]*Version {
	return core.BulkFetchVersions(ctx, purls, c)
}

// BulkFetchVersionsWithConcurrency fetches versions with a custom concurrency limit.
func BulkFetchVersionsWithConcurrency(ctx context.Context, purls []string, c *Client, concurrency int) map[string]*Version {
	return core.BulkFetchVersionsWithConcurrency(ctx, purls, c, concurrency)
}

// BulkFetchLatestVersions fetches the latest version for multiple PURLs in
// parallel using the shared latest-release policy.
func BulkFetchLatestVersions(ctx context.Context, purls []string, c *Client) map[string]*Version {
	return core.BulkFetchLatestVersions(ctx, purls, c)
}

// BulkFetchLatestVersionsWithConcurrency fetches latest versions with a custom concurrency limit.
func BulkFetchLatestVersionsWithConcurrency(ctx context.Context, purls []string, c *Client, concurrency int) map[string]*Version {
	return core.BulkFetchLatestVersionsWithConcurrency(ctx, purls, c, concurrency)
}

// npm-specific provenance metadata. Typed accessors for the
// dist.attestations pointer and dist.signatures array that npm
// publishes alongside a version. Consumers reading these from
// Version.Metadata as map[string]any can use NPMProvenance to get
// typed values without re-implementing the cast.

// NPMAttestationRef mirrors npm's dist.attestations pointer published
// alongside a version when the publisher used trusted publishing.
type NPMAttestationRef = npm.AttestationRef

// NPMSignature mirrors one entry from a version's dist.signatures
// array — an ECDSA P-256 signature over the integrity string with
// keyid identifying the verifying key in /-/npm/v1/keys.
type NPMSignature = npm.Signature

// NPMProvenance reads the npm-specific provenance fields from a
// Version returned by FetchVersionFromPURL or FetchVersions. Returns
// (nil, nil) when no provenance metadata is recorded — the registry
// doesn't always publish either field. The signatures slice may be
// empty even when the attestation pointer is set, and vice versa.
func NPMProvenance(v *Version) (*NPMAttestationRef, []NPMSignature) {
	if v == nil || v.Metadata == nil {
		return nil, nil
	}
	att, _ := v.Metadata["npm:attestations"].(*NPMAttestationRef)
	sigs, _ := v.Metadata["npm:signatures"].([]NPMSignature)
	return att, sigs
}
