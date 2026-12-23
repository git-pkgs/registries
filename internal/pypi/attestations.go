package pypi

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"github.com/git-pkgs/registries/internal/core"
)

const simpleJSONAccept = "application/vnd.pypi.simple.v1+json"

type simpleIndex struct {
	Files []simpleFile `json:"files"`
}

type simpleFile struct {
	Filename   string            `json:"filename"`
	URL        string            `json:"url"`
	Hashes     map[string]string `json:"hashes"`
	Provenance string            `json:"provenance"`
}

type versionFiles struct {
	URLs []struct {
		Filename string `json:"filename"`
	} `json:"urls"`
}

// DiscoverAttestations returns one reference for every file of a version that
// the PyPI Simple API (PEP 691) advertises a provenance URL for. Files
// without a "provenance" link are left out. PEP 740 lets provenance be added
// after a file is published, so call it again to refresh.
//
// The file list comes from the version's JSON metadata and the provenance
// links from the Simple index, which the project JSON does not carry.
func (r *Registry) DiscoverAttestations(ctx context.Context, name, version string) ([]core.AttestationRef, error) {
	var files versionFiles
	versionURL := fmt.Sprintf("%s/pypi/%s/%s/json", r.baseURL, url.PathEscape(name), url.PathEscape(version))
	if err := r.client.GetJSON(ctx, versionURL, &files); err != nil {
		if httpErr, ok := err.(*core.HTTPError); ok && httpErr.IsNotFound() {
			return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name, Version: version}
		}
		return nil, err
	}
	wanted := make(map[string]bool, len(files.URLs))
	for _, f := range files.URLs {
		wanted[f.Filename] = true
	}

	var index simpleIndex
	simpleURL := fmt.Sprintf("%s/simple/%s/", r.baseURL, url.PathEscape(normalizeName(name)))
	headers := http.Header{}
	headers.Set("Accept", simpleJSONAccept)
	if _, err := r.client.GetJSONWithHeaders(ctx, simpleURL, headers, &index); err != nil {
		if httpErr, ok := err.(*core.HTTPError); ok && httpErr.IsNotFound() {
			return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name}
		}
		return nil, err
	}

	refs := []core.AttestationRef{}
	for _, f := range index.Files {
		if !wanted[f.Filename] || f.Provenance == "" {
			continue
		}
		var integrity string
		if sha256, ok := f.Hashes["sha256"]; ok {
			integrity = "sha256-" + sha256
		}
		refs = append(refs, core.AttestationRef{
			Kind:      core.AttestationKindPyPI,
			Filename:  f.Filename,
			Integrity: integrity,
			URL:       f.Provenance,
		})
	}
	return refs, nil
}
