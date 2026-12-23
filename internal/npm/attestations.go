package npm

import (
	"context"
	"net/url"
	"strings"

	"github.com/git-pkgs/registries/internal/core"
)

// DiscoverAttestations returns the attestation reference npm advertises in
// dist.attestations for one version. npm publishes one tarball per version, so
// the result has at most one entry. It is empty when the version has no
// pointer.
func (r *Registry) DiscoverAttestations(ctx context.Context, name, version string) ([]core.AttestationRef, error) {
	var info versionInfo
	var found bool
	if _, err := r.streamPackument(ctx, name, decodeOne(version, &info, &found)); err != nil {
		return nil, err
	}
	if !found {
		return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name, Version: version}
	}
	ref := info.Dist.Attestations
	if ref == nil || ref.URL == "" {
		return []core.AttestationRef{}, nil
	}
	integrity := info.Dist.Integrity
	if integrity == "" && info.Dist.Shasum != "" {
		integrity = "sha1-" + info.Dist.Shasum
	}
	return []core.AttestationRef{{
		Kind:          core.AttestationKindNPM,
		Filename:      tarballFilename(info.Dist.Tarball),
		Integrity:     integrity,
		URL:           ref.URL,
		PredicateType: ref.Provenance.PredicateType,
	}}, nil
}

// tarballFilename returns the last path segment of a tarball URL, for example
// "pkg-1.0.0.tgz" for ".../@scope/pkg/-/pkg-1.0.0.tgz".
func tarballFilename(tarball string) string {
	if u, err := url.Parse(tarball); err == nil {
		tarball = u.Path
	}
	if i := strings.LastIndex(tarball, "/"); i >= 0 {
		return tarball[i+1:]
	}
	return tarball
}
