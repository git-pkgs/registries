package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/git-pkgs/purl"
)

// ErrAttestationsUnsupported is returned when an ecosystem has no per-file
// attestation discovery. It is different from a registry that supports
// discovery and advertises no evidence for a file: that case returns an empty
// slice and a nil error.
var ErrAttestationsUnsupported = errors.New("attestation discovery is not supported for this ecosystem")

// Kinds of attestation reference.
const (
	// AttestationKindNPM is the npm dist.attestations endpoint. It returns
	// {"attestations": [{"predicateType": ..., "bundle": ...}, ...]}.
	AttestationKindNPM = "npm:attestations"
	// AttestationKindPyPI is a PEP 740 per-file provenance endpoint. It returns
	// {"version": 1, "attestation_bundles": [...]}.
	AttestationKindPyPI = "pypi:provenance"
)

// AttestationRef points at the evidence a registry advertises for one
// published file. It is only a pointer: nothing is downloaded or verified when
// one is returned.
type AttestationRef struct {
	// Kind says how to read the response behind URL.
	Kind string
	// Filename is the published file the evidence belongs to.
	Filename string
	// Integrity is the digest of that file as "algorithm-value", for example
	// "sha256-<hex>" (PyPI) or "sha512-<base64>" (npm). It is empty when the
	// registry does not publish one.
	Integrity string
	// URL is where the evidence is fetched from.
	URL string
	// PredicateType is a hint about the in-toto predicate, when the registry
	// advertises it without fetching the bundle.
	PredicateType string
}

// AttestationEvidence is the response behind an AttestationRef.
type AttestationEvidence struct {
	Ref AttestationRef
	// Bundles holds every attestation the registry returned, unparsed and in
	// order. For npm each entry is one element of "attestations"; for PyPI each
	// entry is one element of "attestation_bundles".
	Bundles []json.RawMessage
	// Raw is the response body exactly as received.
	Raw []byte
}

// AttestationDiscoverer is implemented by registries that can list the
// attestation references advertised for each file of a version.
// DiscoverAttestations returns an empty slice when the registry advertises no
// evidence. Call it again to see evidence added after the file was published.
type AttestationDiscoverer interface {
	DiscoverAttestations(ctx context.Context, name, version string) ([]AttestationRef, error)
}

// DiscoverAttestationsFromPURL lists the attestation references for the files
// of a versioned PURL. It returns ErrAttestationsUnsupported for ecosystems
// without discovery.
func DiscoverAttestationsFromPURL(ctx context.Context, purlStr string, client *Client) ([]AttestationRef, error) {
	p, err := purl.Parse(purlStr)
	if err != nil {
		return nil, err
	}
	if p.Version == "" {
		return nil, fmt.Errorf("PURL has no version: %s", purlStr)
	}
	if p.RepositoryURL() == "" && DefaultURL(p.Type) == "" && slices.Contains(SupportedEcosystems(), p.Type) {
		return nil, fmt.Errorf("%w: %s", ErrAttestationsUnsupported, p.Type)
	}
	reg, err := New(p.Type, p.RepositoryURL(), client)
	if err != nil {
		return nil, err
	}
	discoverer, ok := reg.(AttestationDiscoverer)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrAttestationsUnsupported, p.Type)
	}
	return discoverer.DiscoverAttestations(ctx, p.FullName(), p.Version)
}

// FetchAttestation downloads the evidence behind ref through client, so its
// retries, rate limits and response limits apply. Destination checks (blocking
// private and loopback addresses) apply only to a client built with
// WithSafeHTTP. A nil client means DefaultClient(). It does not verify anything.
func FetchAttestation(ctx context.Context, ref AttestationRef, client *Client) (*AttestationEvidence, error) {
	var field string
	switch ref.Kind {
	case AttestationKindNPM:
		field = "attestations"
	case AttestationKindPyPI:
		field = "attestation_bundles"
	default:
		return nil, fmt.Errorf("unknown attestation kind %q", ref.Kind)
	}
	if client == nil {
		client = DefaultClient()
	}
	headers := http.Header{}
	headers.Set("Accept", "application/json")
	body, _, err := client.GetBodyWithHeaders(ctx, ref.URL, headers)
	if err != nil {
		return nil, err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("decoding %s response: %w", ref.Kind, err)
	}
	raw, ok := doc[field]
	if !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, fmt.Errorf("%s response has no %q array", ref.Kind, field)
	}
	var bundles []json.RawMessage
	if err := json.Unmarshal(raw, &bundles); err != nil {
		return nil, fmt.Errorf("decoding %s %q: %w", ref.Kind, field, err)
	}
	return &AttestationEvidence{Ref: ref, Bundles: bundles, Raw: body}, nil
}
