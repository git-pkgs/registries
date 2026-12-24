package pypi

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"net/http"
	"net/url"
	"sort"

	"github.com/git-pkgs/registries/internal/core"
)

const simpleJSONAccept = "application/vnd.pypi.simple.v1+json"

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

// The file list comes from the version JSON because the Simple index lists every release.
func (r *Registry) DiscoverAttestations(ctx context.Context, name, version string) ([]core.AttestationRef, error) {
	var files versionFiles
	versionURL := fmt.Sprintf("%s/pypi/%s/%s/json", r.baseURL, url.PathEscape(normalizeName(name)), url.PathEscape(version))
	if err := r.client.GetJSON(ctx, versionURL, &files); err != nil {
		if httpErr, ok := err.(*core.HTTPError); ok && httpErr.IsNotFound() {
			return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name, Version: version}
		}
		return nil, err
	}
	if files.URLs == nil {
		return nil, fmt.Errorf("pypi version JSON for %s %s has no urls array", name, version)
	}
	wanted := make(map[string]bool, len(files.URLs))
	for _, f := range files.URLs {
		wanted[f.Filename] = true
	}

	simpleURL := fmt.Sprintf("%s/simple/%s/", r.baseURL, url.PathEscape(normalizeName(name)))
	headers := http.Header{}
	headers.Set("Accept", simpleJSONAccept)
	refs := []core.AttestationRef{}
	err := r.client.StreamJSONTextWithHeaders(ctx, simpleURL, headers, func(dec *jsontext.Decoder) error {
		return streamSimpleFiles(dec, func(f simpleFile) {
			if !wanted[f.Filename] || f.Provenance == "" {
				return
			}
			refs = append(refs, core.AttestationRef{
				Kind:      core.AttestationKindPyPI,
				Filename:  f.Filename,
				Integrity: simpleIntegrity(f.Hashes),
				URL:       f.Provenance,
			})
		})
	})
	if err != nil {
		if httpErr, ok := err.(*core.HTTPError); ok && httpErr.IsNotFound() {
			return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name}
		}
		return nil, err
	}
	return refs, nil
}

// simpleIntegrity returns "algorithm-hex" for a file's published hashes,
// preferring sha256 and otherwise the first algorithm by name.
func simpleIntegrity(hashes map[string]string) string {
	if sha256, ok := hashes["sha256"]; ok && sha256 != "" {
		return "sha256-" + sha256
	}
	algorithms := make([]string, 0, len(hashes))
	for algorithm, value := range hashes {
		if value != "" {
			algorithms = append(algorithms, algorithm)
		}
	}
	if len(algorithms) == 0 {
		return ""
	}
	sort.Strings(algorithms)
	return algorithms[0] + "-" + hashes[algorithms[0]]
}

// streamSimpleFiles decodes the "files" array of a Simple index one element at
// a time, so an index of tens of MB is never held whole.
func streamSimpleFiles(dec *jsontext.Decoder, each func(simpleFile)) error {
	if err := expectDelim(dec, '{'); err != nil {
		return err
	}
	sawFiles := false
	for dec.PeekKind() != '}' {
		tok, err := dec.ReadToken()
		if err != nil {
			return err
		}
		if tok.String() != "files" {
			if err := dec.SkipValue(); err != nil {
				return err
			}
			continue
		}
		if dec.PeekKind() != '[' {
			return fmt.Errorf("pypi simple index: files is not an array")
		}
		sawFiles = true
		if err := expectDelim(dec, '['); err != nil {
			return err
		}
		for dec.PeekKind() != ']' {
			var f simpleFile
			if err := jsonv2.UnmarshalDecode(dec, &f, json.DefaultOptionsV1()); err != nil {
				return err
			}
			each(f)
		}
		if err := expectDelim(dec, ']'); err != nil {
			return err
		}
	}
	if !sawFiles {
		return fmt.Errorf("pypi simple index: no files array")
	}
	return expectDelim(dec, '}')
}

func expectDelim(dec *jsontext.Decoder, want jsontext.Kind) error {
	tok, err := dec.ReadToken()
	if err != nil {
		return err
	}
	if tok.Kind() != want {
		return fmt.Errorf("pypi simple index: expected %q, got %v", want, tok)
	}
	return nil
}
