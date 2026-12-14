package oci

import (
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"mime"
	"regexp"
	"strings"
)

// Manifest media types the registry is asked for and accepts.
const (
	MediaTypeOCIManifest        = "application/vnd.oci.image.manifest.v1+json"
	MediaTypeOCIIndex           = "application/vnd.oci.image.index.v1+json"
	MediaTypeDockerManifest     = "application/vnd.docker.distribution.manifest.v2+json"
	MediaTypeDockerManifestList = "application/vnd.docker.distribution.manifest.list.v2+json"
)

// acceptManifest is sent as Accept for every manifest request.
var acceptManifest = []string{
	MediaTypeOCIManifest,
	MediaTypeOCIIndex,
	MediaTypeDockerManifest,
	MediaTypeDockerManifestList,
}

var acceptedManifest = map[string]bool{
	MediaTypeOCIManifest:        true,
	MediaTypeOCIIndex:           true,
	MediaTypeDockerManifest:     true,
	MediaTypeDockerManifestList: true,
}

var (
	// tagPattern is the distribution spec's tag grammar.
	tagPattern = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9._-]{0,127}$`)
	// digestPattern accepts the digest algorithms the client can verify.
	digestPattern = regexp.MustCompile(`^(sha256:[a-f0-9]{64}|sha512:[a-f0-9]{128})$`)
	// descriptorDigestPattern is the image spec's digest grammar. A
	// descriptor may name content with an algorithm the client does not
	// verify.
	descriptorDigestPattern = regexp.MustCompile(`^[a-z0-9]+([+._-][a-z0-9]+)*:[a-zA-Z0-9=_-]+$`)
)

// manifest holds the fields of an image manifest and an image index; a
// document has the ones that apply to its media type.
type manifest struct {
	SchemaVersion int               `json:"schemaVersion"`
	MediaType     string            `json:"mediaType,omitempty"`
	ArtifactType  string            `json:"artifactType,omitempty"`
	Config        *descriptor       `json:"config,omitempty"`
	Layers        []descriptor      `json:"layers,omitempty"`
	Manifests     []descriptor      `json:"manifests,omitempty"`
	Subject       *descriptor       `json:"subject,omitempty"`
	Annotations   map[string]string `json:"annotations,omitempty"`
}

// descriptor is an OCI content descriptor.
type descriptor struct {
	MediaType    string            `json:"mediaType"`
	Digest       string            `json:"digest"`
	Size         int64             `json:"size"`
	URLs         []string          `json:"urls,omitempty"`
	Annotations  map[string]string `json:"annotations,omitempty"`
	Data         string            `json:"data,omitempty"`
	Platform     *platform         `json:"platform,omitempty"`
	ArtifactType string            `json:"artifactType,omitempty"`

	sized bool // size was present in the document
}

// UnmarshalJSON notes whether size was present, so a missing size is told
// apart from a size of zero.
func (d *descriptor) UnmarshalJSON(b []byte) error {
	type plain descriptor
	var raw struct {
		plain
		Size *int64 `json:"size"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	*d = descriptor(raw.plain)
	if raw.Size != nil {
		d.Size, d.sized = *raw.Size, true
	}
	return nil
}

// check reports a descriptor that does not name content: it needs a media
// type, a digest and a size.
func (d *descriptor) check(field string) error {
	switch {
	case d.MediaType == "":
		return fmt.Errorf("%s has no mediaType", field)
	case !descriptorDigestPattern.MatchString(d.Digest):
		return fmt.Errorf("%s has digest %q", field, d.Digest)
	case !d.sized || d.Size < 0:
		return fmt.Errorf("%s has no valid size", field)
	}
	return nil
}

type platform struct {
	Architecture string   `json:"architecture"`
	OS           string   `json:"os"`
	OSVersion    string   `json:"os.version,omitempty"`
	OSFeatures   []string `json:"os.features,omitempty"`
	Variant      string   `json:"variant,omitempty"`
	Features     []string `json:"features,omitempty"`
}

// fetched is a manifest whose bytes matched its digest.
type fetched struct {
	digest    string
	mediaType string
	manifest  manifest
	size      int // bytes of the manifest document
}

// parseManifest checks a manifest response's media type and digest. ref is
// the tag or digest the request named. headerDigest is the
// Docker-Content-Digest response header, if any.
func parseManifest(body []byte, contentType, headerDigest, ref string) (*fetched, error) {
	mediaType := contentType
	if parsed, _, err := mime.ParseMediaType(contentType); err == nil {
		mediaType = parsed
	}
	if !acceptedManifest[mediaType] {
		return nil, fmt.Errorf("%w: %s is served as %q", ErrUnexpectedMediaType, ref, contentType)
	}

	digest := "sha256:" + hexDigest("sha256", body)
	if headerDigest != "" {
		if !digestPattern.MatchString(headerDigest) {
			return nil, fmt.Errorf("%w: %s has Docker-Content-Digest %q", ErrMalformed, ref, headerDigest)
		}
		if err := verifyDigest(body, headerDigest); err != nil {
			return nil, fmt.Errorf("%w: %s does not match its Docker-Content-Digest", err, ref)
		}
		digest = headerDigest
	}
	if isDigest(ref) {
		if err := verifyDigest(body, ref); err != nil {
			return nil, fmt.Errorf("%w: %s", err, ref)
		}
		digest = ref
	}

	var m manifest
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrMalformed, ref, err)
	}
	if m.SchemaVersion != 2 { //nolint:mnd // the only schema version of OCI and Docker v2 manifests
		return nil, fmt.Errorf("%w: %s has schemaVersion %d", ErrMalformed, ref, m.SchemaVersion)
	}
	if m.MediaType != "" && m.MediaType != mediaType {
		return nil, fmt.Errorf("%w: %s is served as %q but declares %q", ErrUnexpectedMediaType, ref, mediaType, m.MediaType)
	}
	if err := checkFields(body, &m, mediaType); err != nil {
		return nil, fmt.Errorf("%w: %s %w", ErrMalformed, ref, err)
	}
	return &fetched{digest: digest, mediaType: mediaType, manifest: m, size: len(body)}, nil
}

// checkFields checks that a manifest has config and layers and an index
// has manifests. An empty array is present; an absent or null field is
// not. Both the exact field names in body and the decoded values in m must
// have them: Go decodes JSON names case-insensitively, so "Manifests" alone
// would fill the field, while a later "Config":null would clear it. Every
// descriptor present must name content.
func checkFields(body []byte, m *manifest, mediaType string) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return err
	}
	required := []string{"config", "layers"}
	decoded := []bool{m.Config != nil, m.Layers != nil}
	if mediaType == MediaTypeOCIIndex || mediaType == MediaTypeDockerManifestList {
		required = []string{"manifests"}
		decoded = []bool{m.Manifests != nil}
	}
	for i, name := range required {
		if raw, ok := fields[name]; !ok || string(raw) == "null" || !decoded[i] {
			return fmt.Errorf("has no %s", name)
		}
	}
	if m.Config != nil {
		if err := m.Config.check("config"); err != nil {
			return err
		}
	}
	if m.Subject != nil {
		if err := m.Subject.check("subject"); err != nil {
			return err
		}
	}
	for name, list := range map[string][]descriptor{"layers": m.Layers, "manifests": m.Manifests} {
		for i := range list {
			if err := list[i].check(fmt.Sprintf("%s[%d]", name, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

func isDigest(ref string) bool {
	return strings.Contains(ref, ":")
}

func verifyDigest(body []byte, digest string) error {
	algorithm, want, _ := strings.Cut(digest, ":")
	if got := hexDigest(algorithm, body); got != want {
		return fmt.Errorf("%w: got %s:%s, want %s", ErrDigestMismatch, algorithm, got, digest)
	}
	return nil
}

func newHash(algorithm string) hash.Hash {
	if algorithm == "sha512" {
		return sha512.New()
	}
	return sha256.New()
}

func hexDigest(algorithm string, body []byte) string {
	h := newHash(algorithm)
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

// integrity converts a digest to the sha256-<base64> form Version.Integrity
// uses.
func integrity(digest string) string {
	algorithm, encoded, _ := strings.Cut(digest, ":")
	raw, err := hex.DecodeString(encoded)
	if err != nil {
		return ""
	}
	return algorithm + "-" + base64.StdEncoding.EncodeToString(raw)
}

// toMap returns the descriptor's fields, leaving out empty ones, so callers
// read metadata without this package's types.
func (d descriptor) toMap() map[string]any {
	out := map[string]any{"mediaType": d.MediaType, "digest": d.Digest, "size": d.Size}
	if len(d.URLs) > 0 {
		out["urls"] = append([]string(nil), d.URLs...)
	}
	if len(d.Annotations) > 0 {
		out["annotations"] = copyAnnotations(d.Annotations)
	}
	if d.Data != "" {
		out["data"] = d.Data
	}
	if d.ArtifactType != "" {
		out["artifactType"] = d.ArtifactType
	}
	if p := d.Platform; p != nil {
		pm := map[string]any{"architecture": p.Architecture, "os": p.OS}
		if p.OSVersion != "" {
			pm["os.version"] = p.OSVersion
		}
		if len(p.OSFeatures) > 0 {
			pm["os.features"] = append([]string(nil), p.OSFeatures...)
		}
		if p.Variant != "" {
			pm["variant"] = p.Variant
		}
		if len(p.Features) > 0 {
			pm["features"] = append([]string(nil), p.Features...)
		}
		out["platform"] = pm
	}
	return out
}

func descriptorMaps(ds []descriptor) []map[string]any {
	out := make([]map[string]any, len(ds))
	for i, d := range ds {
		out[i] = d.toMap()
	}
	return out
}

func copyAnnotations(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
