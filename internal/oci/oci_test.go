package oci

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/git-pkgs/registries/client"
	"github.com/git-pkgs/registries/internal/core"
)

const (
	testRepo  = "acme/widget"
	goodToken = "token-for-widget"
)

// manifestDoc is one manifest the fake registry serves.
type manifestDoc struct {
	mediaType string
	body      []byte
}

func doc(t *testing.T, mediaType string, v any) manifestDoc {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return manifestDoc{mediaType: mediaType, body: body}
}

func digestOf(body []byte) string {
	sum := sha256.Sum256(body)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// fakeRegistry serves one repository's tags and manifests. It can demand a
// Bearer token or Basic credentials.
type fakeRegistry struct {
	t        *testing.T
	repo     string
	tags     []string
	byTag    map[string]string
	byDigest map[string]manifestDoc

	pageSize int
	// auth is "", "bearer" or "basic".
	auth string
	// tokenCreds, when set, is the user:password the token service and
	// Basic challenge require.
	tokenCreds string
	// realm overrides the Bearer realm.
	realm string
	// combined sends Basic and Bearer challenges in one field, Basic first.
	combined bool

	omitDigest   bool
	headerDigest map[string]string
	// headDigest answers a HEAD for a tag with this digest, whether or not
	// the tag or the digest exists.
	headDigest  map[string]string
	contentType map[string]string

	server *httptest.Server

	mu            sync.Mutex
	tokenRequests []*http.Request
	tagsQueries   []string
	// manifestRequests records each manifest request as "METHOD ref".
	manifestRequests []string
}

func newFakeRegistry(t *testing.T) *fakeRegistry {
	t.Helper()
	f := &fakeRegistry{
		t:            t,
		repo:         testRepo,
		byTag:        map[string]string{},
		byDigest:     map[string]manifestDoc{},
		headerDigest: map[string]string{},
		contentType:  map[string]string{},
	}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeRegistry) push(tag string, d manifestDoc) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	digest := digestOf(d.body)
	f.byDigest[digest] = d
	if tag != "" {
		if _, ok := f.byTag[tag]; !ok {
			f.tags = append(f.tags, tag)
		}
		f.byTag[tag] = digest
	}
	return digest
}

// url is the repository URL a Registry is configured with.
func (f *fakeRegistry) url() string {
	return f.server.URL + "/" + f.repo
}

func (f *fakeRegistry) registry(t *testing.T, opts ...client.Option) *Registry {
	t.Helper()
	c := core.DefaultClient()
	c.MaxRetries = 0
	c.BaseDelay = 0
	for _, opt := range opts {
		opt(c)
	}
	return New(f.url(), c)
}

func (f *fakeRegistry) basic() string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(f.tokenCreds))
}

func (f *fakeRegistry) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/token" {
		f.serveToken(w, r)
		return
	}
	if !f.authorized(w, r) {
		return
	}
	prefix := "/v2/" + f.repo + "/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		http.Error(w, `{"errors":[{"code":"NAME_UNKNOWN"}]}`, http.StatusNotFound)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, prefix)
	switch {
	case rest == "tags/list":
		f.serveTags(w, r)
	case strings.HasPrefix(rest, "manifests/"):
		f.serveManifest(w, r, strings.TrimPrefix(rest, "manifests/"))
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeRegistry) authorized(w http.ResponseWriter, r *http.Request) bool {
	switch f.auth {
	case "bearer":
		if r.Header.Get("Authorization") == "Bearer "+goodToken {
			return true
		}
		realm := f.realm
		if realm == "" {
			realm = f.server.URL + "/token"
		}
		bearer := fmt.Sprintf(`Bearer realm=%q,service="fake-registry",scope="repository:%s:pull"`, realm, f.repo)
		if f.combined {
			bearer = `Basic realm="fake, registry", ` + bearer
		}
		w.Header().Set("WWW-Authenticate", bearer)
	case "basic":
		if r.Header.Get("Authorization") == f.basic() {
			return true
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="fake-registry"`)
	default:
		return true
	}
	http.Error(w, `{"errors":[{"code":"UNAUTHORIZED"}]}`, http.StatusUnauthorized)
	return false
}

func (f *fakeRegistry) serveToken(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.tokenRequests = append(f.tokenRequests, r.Clone(context.Background()))
	f.mu.Unlock()
	if f.tokenCreds != "" && r.Header.Get("Authorization") != f.basic() {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	_, _ = fmt.Fprintf(w, `{"token":%q,"expires_in":300}`, goodToken)
}

// edit changes the served state while requests may be in flight.
func (f *fakeRegistry) edit(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

func (f *fakeRegistry) serveTags(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	tags := append([]string(nil), f.tags...)
	f.tagsQueries = append(f.tagsQueries, r.URL.RawQuery)
	f.mu.Unlock()
	sort.Strings(tags)
	start := 0
	if last := r.URL.Query().Get("last"); last != "" {
		start = sort.SearchStrings(tags, last) + 1
	}
	end := len(tags)
	if f.pageSize > 0 && start+f.pageSize < end {
		end = start + f.pageSize
		w.Header().Set("Link", fmt.Sprintf(`</v2/%s/tags/list?n=%d&last=%s>; rel="next"`, f.repo, f.pageSize, tags[end-1]))
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"name": f.repo, "tags": tags[start:end]})
}

func (f *fakeRegistry) serveManifest(w http.ResponseWriter, r *http.Request, ref string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.manifestRequests = append(f.manifestRequests, r.Method+" "+ref)
	if d, ok := f.headDigest[ref]; ok && r.Method == http.MethodHead {
		w.Header().Set("Docker-Content-Digest", d)
		return
	}
	if accept := r.Header.Values("Accept"); !reflect.DeepEqual(accept, acceptManifest) {
		f.t.Errorf("manifest Accept = %q, want %q", accept, acceptManifest)
	}
	digest := ref
	if !strings.Contains(ref, ":") {
		digest = f.byTag[ref]
	}
	d, ok := f.byDigest[digest]
	if !ok {
		http.Error(w, `{"errors":[{"code":"MANIFEST_UNKNOWN"}]}`, http.StatusNotFound)
		return
	}
	contentType := d.mediaType
	if ct, ok := f.contentType[ref]; ok {
		contentType = ct
	}
	w.Header().Set("Content-Type", contentType)
	if !f.omitDigest {
		header := digest
		if h, ok := f.headerDigest[ref]; ok {
			header = h
		}
		w.Header().Set("Docker-Content-Digest", header)
	}
	_, _ = w.Write(d.body)
}

// Fixtures.

func ociImage(t *testing.T, version string) manifestDoc {
	t.Helper()
	return doc(t, MediaTypeOCIManifest, map[string]any{
		"schemaVersion": 2,
		"mediaType":     MediaTypeOCIManifest,
		"config": map[string]any{
			"mediaType": "application/vnd.oci.image.config.v1+json",
			"digest":    "sha256:" + strings.Repeat("c", 64),
			"size":      1470,
		},
		"layers": []any{map[string]any{
			"mediaType": "application/vnd.oci.image.layer.v1.tar+gzip",
			"digest":    "sha256:" + strings.Repeat("1", 64),
			"size":      3370706,
		}},
		"annotations": map[string]string{
			annotationCreated:     "2026-11-30T08:12:45Z",
			annotationDescription: "A widget server",
			annotationSource:      "https://github.com/acme/widget",
			annotationURL:         "https://widget.example",
			annotationVersion:     version,
			annotationLicenses:    "Apache-2.0",
			annotationAuthors:     "Acme Maintainers <oss@acme.example>",
		},
	})
}

func ociIndex(t *testing.T) manifestDoc {
	t.Helper()
	return doc(t, MediaTypeOCIIndex, map[string]any{
		"schemaVersion": 2,
		"mediaType":     MediaTypeOCIIndex,
		"manifests": []any{
			map[string]any{
				"mediaType": MediaTypeOCIManifest,
				"digest":    "sha256:" + strings.Repeat("a", 64),
				"size":      1024,
				"platform":  map[string]any{"architecture": "amd64", "os": "linux"},
			},
			map[string]any{
				"mediaType": MediaTypeOCIManifest,
				"digest":    "sha256:" + strings.Repeat("b", 64),
				"size":      1025,
				"platform": map[string]any{
					"architecture": "arm64", "os": "linux", "variant": "v8",
					"os.features": []string{"sse4"},
				},
			},
		},
		"annotations": map[string]string{annotationVersion: "2.0.0"},
	})
}

func dockerManifest(t *testing.T) manifestDoc {
	t.Helper()
	return doc(t, MediaTypeDockerManifest, map[string]any{
		"schemaVersion": 2,
		"mediaType":     MediaTypeDockerManifest,
		"config": map[string]any{
			"mediaType": "application/vnd.docker.container.image.v1+json",
			"digest":    "sha256:" + strings.Repeat("d", 64),
			"size":      7023,
		},
		"layers": []any{map[string]any{
			"mediaType": "application/vnd.docker.image.rootfs.diff.tar.gzip",
			"digest":    "sha256:" + strings.Repeat("e", 64),
			"size":      32654,
		}},
	})
}

func dockerList(t *testing.T) manifestDoc {
	t.Helper()
	return doc(t, MediaTypeDockerManifestList, map[string]any{
		"schemaVersion": 2,
		"mediaType":     MediaTypeDockerManifestList,
		"manifests": []any{map[string]any{
			"mediaType": MediaTypeDockerManifest,
			"digest":    "sha256:" + strings.Repeat("f", 64),
			"size":      7143,
			"platform":  map[string]any{"architecture": "ppc64le", "os": "linux"},
		}},
	})
}

// helmChart follows Helm's chart manifest fixture.
func helmChart(t *testing.T) manifestDoc {
	t.Helper()
	return doc(t, MediaTypeOCIManifest, map[string]any{
		"schemaVersion": 2,
		"config": map[string]any{
			"mediaType": "application/vnd.cncf.helm.config.v1+json",
			"digest":    "sha256:8221eb8ee7da3e4c0e5d8bd2d8a5e4e83e0bbd36a14c57dfc0a6e1aa8bec8bf3",
			"size":      117,
		},
		"layers": []any{
			map[string]any{
				"mediaType": "application/vnd.cncf.helm.chart.content.v1.tar+gzip",
				"digest":    "sha256:31fb454efb3c69fafe53672598006790122269a1b3b458607dbe106aba7059ef",
				"size":      973,
			},
			map[string]any{
				"mediaType": "application/vnd.cncf.helm.chart.provenance.v1.prov",
				"digest":    "sha256:b0a02b7412f78ae93324d48df8fcc316d8482e5ad7827b5b238657a29a22f256",
				"size":      695,
			},
		},
		"annotations": map[string]string{
			annotationTitle:       "mychart",
			annotationVersion:     "0.1.0",
			annotationDescription: "A Helm chart for Kubernetes",
		},
	})
}

func versionByTag(t *testing.T, versions []core.Version, tag string) core.Version {
	t.Helper()
	for _, v := range versions {
		for _, got := range v.Metadata["tags"].([]string) {
			if got == tag {
				return v
			}
		}
	}
	t.Fatalf("no version tagged %q in %+v", tag, versions)
	return core.Version{}
}

// Tests.

func TestAnonymousRegistry(t *testing.T) {
	f := newFakeRegistry(t)
	image := ociImage(t, "1.2.3")
	digest := f.push("1.2.3", image)

	versions, err := f.registry(t).FetchVersions(context.Background(), "widget")
	if err != nil {
		t.Fatalf("FetchVersions: %v", err)
	}
	if len(versions) != 1 {
		t.Fatalf("versions = %+v", versions)
	}
	v := versions[0]
	sum := sha256.Sum256(image.body)
	if v.Number != digest || v.Integrity != "sha256-"+base64.StdEncoding.EncodeToString(sum[:]) {
		t.Errorf("number, integrity = %q, %q", v.Number, v.Integrity)
	}
	if v.Licenses != "Apache-2.0" || !v.PublishedAt.Equal(time.Date(2026, 11, 30, 8, 12, 45, 0, time.UTC)) {
		t.Errorf("licenses, published = %q, %v", v.Licenses, v.PublishedAt)
	}
	meta := v.Metadata
	if meta["mediaType"] != MediaTypeOCIManifest || meta["version"] != "1.2.3" ||
		!reflect.DeepEqual(meta["tags"], []string{"1.2.3"}) {
		t.Errorf("metadata = %+v", meta)
	}
	config := meta["config"].(map[string]any)
	layers := meta["layers"].([]map[string]any)
	if config["mediaType"] != "application/vnd.oci.image.config.v1+json" || len(layers) != 1 ||
		layers[0]["size"] != int64(3370706) {
		t.Errorf("config = %+v, layers = %+v", config, layers)
	}
	if meta["annotations"].(map[string]string)[annotationSource] != "https://github.com/acme/widget" {
		t.Errorf("annotations = %+v", meta["annotations"])
	}
	if len(f.tokenRequests) != 0 {
		t.Errorf("token requests = %d, want none", len(f.tokenRequests))
	}
}

func TestBearerAuthentication(t *testing.T) {
	f := newFakeRegistry(t)
	f.auth = "bearer"
	f.push("1.0.0", ociImage(t, "1.0.0"))
	f.push("2.0.0", ociImage(t, "2.0.0"))

	versions, err := f.registry(t).FetchVersions(context.Background(), testRepo)
	if err != nil {
		t.Fatalf("FetchVersions: %v", err)
	}
	if len(versions) != 2 {
		t.Fatalf("versions = %+v", versions)
	}
	if len(f.tokenRequests) != 1 {
		t.Fatalf("token requests = %d, want one, reused for every request", len(f.tokenRequests))
	}
	q := f.tokenRequests[0].URL.Query()
	if q.Get("service") != "fake-registry" || q.Get("scope") != "repository:"+testRepo+":pull" {
		t.Errorf("token query = %v", q)
	}
	if auth := f.tokenRequests[0].Header.Get("Authorization"); auth != "" {
		t.Errorf("anonymous token request sent Authorization %q", auth)
	}
}

func TestCallerCredentials(t *testing.T) {
	f := newFakeRegistry(t)
	f.auth = "bearer"
	f.tokenCreds = "robot:s3cret-password"
	f.push("1.0.0", ociImage(t, "1.0.0"))

	host := strings.TrimPrefix(f.server.URL, "http://")
	reg := f.registry(t, client.WithOCICredentials(host, "robot", "s3cret-password"))
	versions, err := reg.FetchVersions(context.Background(), testRepo)
	if err != nil {
		t.Fatalf("FetchVersions: %v", err)
	}
	if len(f.tokenRequests) != 1 || f.tokenRequests[0].Header.Get("Authorization") != f.basic() {
		t.Fatalf("token requests = %+v", f.tokenRequests)
	}
	out, _ := json.Marshal(versions)
	for _, secret := range []string{"s3cret-password", goodToken, base64.StdEncoding.EncodeToString([]byte(f.tokenCreds))} {
		if strings.Contains(string(out), secret) {
			t.Errorf("metadata holds a secret: %s", out)
		}
	}

	// Without credentials the token service refuses.
	_, err = f.registry(t).FetchVersions(context.Background(), testRepo)
	if !errors.Is(err, ErrUnauthorized) {
		t.Errorf("without credentials: err = %v, want ErrUnauthorized", err)
	}
}

// Credentials go to a token service on another host only over HTTPS.
func TestCredentialsNotSentToPlainHTTPRealmElsewhere(t *testing.T) {
	var sawAuth string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth = r.Header.Get("Authorization")
		_, _ = fmt.Fprintf(w, `{"access_token":%q}`, goodToken)
	}))
	defer other.Close()
	f := newFakeRegistry(t)
	f.auth = "bearer"
	f.realm = other.URL + "/token"
	f.push("1.0.0", ociImage(t, "1.0.0"))

	host := strings.TrimPrefix(f.server.URL, "http://")
	reg := f.registry(t, client.WithOCICredentials(host, "robot", "s3cret-password"))
	if _, err := reg.FetchVersions(context.Background(), testRepo); err != nil {
		t.Fatalf("FetchVersions: %v", err)
	}
	if sawAuth != "" {
		t.Errorf("plain HTTP token service on another host got Authorization %q", sawAuth)
	}
}

func TestBasicChallenge(t *testing.T) {
	f := newFakeRegistry(t)
	f.auth = "basic"
	f.tokenCreds = "robot:s3cret-password"
	f.push("1.0.0", ociImage(t, "1.0.0"))

	host := strings.TrimPrefix(f.server.URL, "http://")
	reg := f.registry(t, client.WithOCICredentials(host, "robot", "s3cret-password"))
	if _, err := reg.FetchVersions(context.Background(), testRepo); err != nil {
		t.Fatalf("FetchVersions: %v", err)
	}
	if _, err := f.registry(t).FetchVersions(context.Background(), testRepo); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("without credentials: err = %v, want ErrUnauthorized", err)
	}
}

func TestPaginatedTags(t *testing.T) {
	f := newFakeRegistry(t)
	f.pageSize = 2
	for i := range 5 {
		f.push(fmt.Sprintf("v%d", i), ociImage(t, strconv.Itoa(i)))
	}
	versions, err := f.registry(t).FetchVersions(context.Background(), testRepo)
	if err != nil {
		t.Fatalf("FetchVersions: %v", err)
	}
	if len(versions) != 5 {
		t.Fatalf("got %d versions, want 5 across three pages", len(versions))
	}
}

func TestNextLinkStaysOnRegistry(t *testing.T) {
	r := &Registry{baseURL: "https://reg.example", host: "reg.example"}
	page, _ := url.Parse("https://reg.example/v2/a/tags/list")
	moved, _ := url.Parse("https://reg.example/v2/mirror/tags/list")
	if got, _ := r.nextLink(moved, []string{`<list?last=m>; rel="next"`}); got != "https://reg.example/v2/mirror/tags/list?last=m" {
		t.Errorf("relative link after a redirect resolved to %q", got)
	}
	for _, tt := range []struct {
		links []string
		want  string
		err   bool
	}{
		{[]string{"</v2/a/tags/list?last=t>; rel=\t\"next\""}, "https://reg.example/v2/a/tags/list?last=t", false},
		{[]string{`</v2/a/tags/list?last=f>; rel="next"; rel="prev"`}, "https://reg.example/v2/a/tags/list?last=f", false},
		{[]string{`</v2/a/tags/list?last=f>; rel="prev"; rel="next"`}, "", false},
		{[]string{`<http://reg.example/v2/a/tags/list>; rel="next"`}, "", true},
		{[]string{`</v2/a/tags/list?last=x>; rel="next"`}, "https://reg.example/v2/a/tags/list?last=x", false},
		{[]string{`<https://reg.example/v2/a/tags/list?last=y>; rel=next`}, "https://reg.example/v2/a/tags/list?last=y", false},
		{[]string{`<https://other.example/v2/a/tags/list>; rel="next"`}, "", true},
		{[]string{`</v2/a/tags/list?last=z>; rel="prev"`}, "", false},
		{[]string{`</v2/a/tags/list?last=a,b>; rel="next"`}, "https://reg.example/v2/a/tags/list?last=a,b", false},
		{[]string{`</v2/a/tags/list?p=1>; rel="prev", </v2/a/tags/list?p=3>; title="x, y"; rel="next"`}, "https://reg.example/v2/a/tags/list?p=3", false},
		{nil, "", false},
	} {
		got, err := r.nextLink(page, tt.links)
		if got != tt.want || (err != nil) != tt.err {
			t.Errorf("nextLink(%q) = %q, %v", tt.links, got, err)
		}
	}
}

func TestTwoTagsOneDigest(t *testing.T) {
	f := newFakeRegistry(t)
	image := ociImage(t, "1.0.0")
	digest := f.push("1.0.0", image)
	f.push("latest", image)
	f.push("2.0.0", ociImage(t, "2.0.0"))

	reg := f.registry(t)
	versions, err := reg.FetchVersions(context.Background(), testRepo)
	if err != nil {
		t.Fatalf("FetchVersions: %v", err)
	}
	if len(versions) != 2 {
		t.Fatalf("versions = %+v, want two digests", versions)
	}
	v := versionByTag(t, versions, "latest")
	if v.Number != digest || !reflect.DeepEqual(v.Metadata["tags"], []string{"1.0.0", "latest"}) {
		t.Errorf("version = %+v", v)
	}

	pkg, err := reg.FetchPackage(context.Background(), testRepo)
	if err != nil {
		t.Fatalf("FetchPackage: %v", err)
	}
	if pkg.LatestVersion != "" {
		t.Errorf("LatestVersion = %q, want none: tags are mutable", pkg.LatestVersion)
	}
	if !reflect.DeepEqual(pkg.Metadata["tags"], []string{"1.0.0", "2.0.0", "latest"}) {
		t.Errorf("package tags = %v", pkg.Metadata["tags"])
	}
}

func TestPackageAnnotations(t *testing.T) {
	f := newFakeRegistry(t)
	f.push("1.0.0", ociImage(t, "1.0.0"))
	f.push("2.0.0", ociImage(t, "2.0.0"))

	reg := f.registry(t)
	pkg, err := reg.FetchPackage(context.Background(), "widget")
	if err != nil {
		t.Fatalf("FetchPackage: %v", err)
	}
	if pkg.Name != testRepo || pkg.Description != "A widget server" || pkg.Repository != "https://github.com/acme/widget" ||
		pkg.Homepage != "https://widget.example" || pkg.Licenses != "Apache-2.0" {
		t.Errorf("package = %+v", pkg)
	}
	maintainers, err := reg.FetchMaintainers(context.Background(), "widget")
	if err != nil || !reflect.DeepEqual(maintainers, []core.Maintainer{{Name: "Acme Maintainers <oss@acme.example>"}}) {
		t.Errorf("maintainers = %+v, err = %v", maintainers, err)
	}

	// Versions that disagree leave the package field empty.
	other := ociImage(t, "3.0.0")
	var m map[string]any
	_ = json.Unmarshal(other.body, &m)
	m["annotations"].(map[string]any)[annotationDescription] = "Something else"
	f.push("3.0.0", doc(t, MediaTypeOCIManifest, m))
	pkg, err = reg.FetchPackage(context.Background(), "widget")
	if err != nil || pkg.Description != "" || pkg.Licenses != "Apache-2.0" {
		t.Errorf("package = %+v, err = %v", pkg, err)
	}
}

func TestIndexAndPlatforms(t *testing.T) {
	f := newFakeRegistry(t)
	f.push("2.0.0", ociIndex(t))
	versions, err := f.registry(t).FetchVersions(context.Background(), testRepo)
	if err != nil {
		t.Fatalf("FetchVersions: %v", err)
	}
	meta := versions[0].Metadata
	manifests := meta["manifests"].([]map[string]any)
	if meta["mediaType"] != MediaTypeOCIIndex || meta["version"] != "2.0.0" || len(manifests) != 2 {
		t.Fatalf("metadata = %+v", meta)
	}
	want := map[string]any{"architecture": "arm64", "os": "linux", "variant": "v8", "os.features": []string{"sse4"}}
	if got := manifests[1]["platform"]; !reflect.DeepEqual(got, want) {
		t.Errorf("platform = %#v, want %#v", got, want)
	}
	if _, ok := meta["layers"]; ok {
		t.Error("an index has layers in its metadata")
	}
}

func TestDockerMediaTypes(t *testing.T) {
	f := newFakeRegistry(t)
	f.push("v2", dockerManifest(t))
	f.push("multi", dockerList(t))
	versions, err := f.registry(t).FetchVersions(context.Background(), testRepo)
	if err != nil {
		t.Fatalf("FetchVersions: %v", err)
	}
	v2 := versionByTag(t, versions, "v2").Metadata
	if v2["mediaType"] != MediaTypeDockerManifest || v2["config"].(map[string]any)["mediaType"] != "application/vnd.docker.container.image.v1+json" {
		t.Errorf("docker manifest metadata = %+v", v2)
	}
	list := versionByTag(t, versions, "multi").Metadata
	platform := list["manifests"].([]map[string]any)[0]["platform"].(map[string]any)
	if list["mediaType"] != MediaTypeDockerManifestList || platform["architecture"] != "ppc64le" {
		t.Errorf("docker list metadata = %+v", list)
	}
}

func TestHelmChartArtifact(t *testing.T) {
	f := newFakeRegistry(t)
	f.push("0.1.0", helmChart(t))
	versions, err := f.registry(t).FetchVersions(context.Background(), testRepo)
	if err != nil {
		t.Fatalf("FetchVersions: %v", err)
	}
	meta := versions[0].Metadata
	layers := meta["layers"].([]map[string]any)
	if meta["config"].(map[string]any)["mediaType"] != "application/vnd.cncf.helm.config.v1+json" ||
		len(layers) != 2 ||
		layers[0]["mediaType"] != "application/vnd.cncf.helm.chart.content.v1.tar+gzip" ||
		layers[1]["mediaType"] != "application/vnd.cncf.helm.chart.provenance.v1.prov" {
		t.Errorf("metadata = %+v", meta)
	}
	if meta["title"] != "mychart" || meta["version"] != "0.1.0" {
		t.Errorf("title, version = %v, %v", meta["title"], meta["version"])
	}
}

func TestArtifactTypeAndSubject(t *testing.T) {
	f := newFakeRegistry(t)
	subject := f.push("1.0.0", ociImage(t, "1.0.0"))
	sbom := doc(t, MediaTypeOCIManifest, map[string]any{
		"schemaVersion": 2,
		"mediaType":     MediaTypeOCIManifest,
		"artifactType":  "application/spdx+json",
		"config":        map[string]any{"mediaType": "application/vnd.oci.empty.v1+json", "digest": "sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a", "size": 2, "data": "e30="},
		"layers":        []any{map[string]any{"mediaType": "application/spdx+json", "digest": "sha256:" + strings.Repeat("5", 64), "size": 900}},
		"subject":       map[string]any{"mediaType": MediaTypeOCIManifest, "digest": subject, "size": 1000},
	})
	f.push("sha256-sbom", sbom)
	versions, err := f.registry(t).FetchVersions(context.Background(), testRepo)
	if err != nil {
		t.Fatalf("FetchVersions: %v", err)
	}
	meta := versionByTag(t, versions, "sha256-sbom").Metadata
	if meta["artifactType"] != "application/spdx+json" || meta["subject"].(map[string]any)["digest"] != subject ||
		meta["config"].(map[string]any)["data"] != "e30=" {
		t.Errorf("metadata = %+v", meta)
	}
}

func TestFetchVersionByDigestAndTag(t *testing.T) {
	f := newFakeRegistry(t)
	digest := f.push("1.0.0", ociImage(t, "1.0.0"))
	reg := f.registry(t)

	v, err := reg.FetchVersion(context.Background(), "widget", digest)
	if err != nil || v.Number != digest {
		t.Fatalf("by digest: %+v, %v", v, err)
	}
	if _, ok := v.Metadata["tags"]; ok {
		t.Errorf("a version read by digest lists tags: %v", v.Metadata["tags"])
	}
	v, err = reg.FetchVersion(context.Background(), "widget", "1.0.0")
	if err != nil || v.Number != digest || !reflect.DeepEqual(v.Metadata["tags"], []string{"1.0.0"}) {
		t.Errorf("by tag: %+v, %v", v, err)
	}
}

func TestDigestMismatch(t *testing.T) {
	f := newFakeRegistry(t)
	digest := f.push("1.0.0", ociImage(t, "1.0.0"))
	other := f.push("2.0.0", ociImage(t, "2.0.0"))
	f.edit(func() { f.headerDigest["1.0.0"] = other })
	reg := f.registry(t)

	if _, err := reg.FetchVersion(context.Background(), testRepo, "1.0.0"); !errors.Is(err, ErrDigestMismatch) {
		t.Errorf("wrong Docker-Content-Digest: err = %v, want ErrDigestMismatch", err)
	}

	// A listing fetches the digest a HEAD names then checks the bytes.
	var otherDoc manifestDoc
	f.edit(func() {
		delete(f.headerDigest, "1.0.0")
		otherDoc = f.byDigest[other]
		f.byDigest[other] = f.byDigest[digest]
	})
	if _, err := reg.FetchVersions(context.Background(), testRepo); !errors.Is(err, ErrDigestMismatch) {
		t.Errorf("wrong bytes for a listed digest: err = %v, want ErrDigestMismatch", err)
	}

	// A registry serving other bytes for a requested digest, with a
	// Docker-Content-Digest that matches those bytes: only the requested
	// digest shows the mismatch.
	f.edit(func() {
		f.byDigest[other] = otherDoc
		f.byDigest[digest] = otherDoc
		f.headerDigest[digest] = other
	})
	if _, err := reg.FetchVersion(context.Background(), testRepo, digest); !errors.Is(err, ErrDigestMismatch) {
		t.Errorf("wrong bytes for a digest: err = %v, want ErrDigestMismatch", err)
	}

	f.edit(func() { f.headerDigest["2.0.0"] = "md5:abcd" })
	if _, err := reg.FetchVersion(context.Background(), testRepo, "2.0.0"); !errors.Is(err, ErrMalformed) {
		t.Errorf("unsupported digest algorithm: err = %v, want ErrMalformed", err)
	}
}

func TestContentTypeMismatch(t *testing.T) {
	f := newFakeRegistry(t)
	f.push("json", ociImage(t, "1.0.0"))
	f.contentType["json"] = "application/json"
	f.push("index", ociImage(t, "2.0.0"))
	f.contentType["index"] = MediaTypeOCIIndex // the body declares an image manifest
	// Helm charts carry no mediaType field, so only the header can be wrong.
	f.push("helm-html", helmChart(t))
	f.contentType["helm-html"] = "text/html"
	f.push("schema1", helmChart(t))
	f.contentType["schema1"] = "application/vnd.docker.distribution.manifest.v1+prettyjws"
	f.push("params", ociImage(t, "3.0.0"))
	f.contentType["params"] = MediaTypeOCIManifest + "; charset=utf-8"
	reg := f.registry(t)

	for _, tag := range []string{"json", "index", "helm-html", "schema1"} {
		if _, err := reg.FetchVersion(context.Background(), testRepo, tag); !errors.Is(err, ErrUnexpectedMediaType) {
			t.Errorf("%s: err = %v, want ErrUnexpectedMediaType", tag, err)
		}
	}
	if _, err := reg.FetchVersion(context.Background(), testRepo, "params"); err != nil {
		t.Errorf("media type with parameters: %v", err)
	}
}

// An older registry that sends no Docker-Content-Digest gets the digest
// computed from the bytes.
func TestMissingDigestHeader(t *testing.T) {
	f := newFakeRegistry(t)
	f.omitDigest = true
	digest := f.push("1.0.0", ociImage(t, "1.0.0"))
	reg := f.registry(t)
	versions, err := reg.FetchVersions(context.Background(), testRepo)
	if err != nil || len(versions) != 1 || versions[0].Number != digest {
		t.Fatalf("versions = %+v, err = %v", versions, err)
	}
	if _, err := reg.FetchVersion(context.Background(), testRepo, digest); err != nil {
		t.Errorf("by digest without the header: %v", err)
	}
}

func TestNotFound(t *testing.T) {
	f := newFakeRegistry(t)
	f.push("1.0.0", ociImage(t, "1.0.0"))
	ctx := context.Background()

	missing := New(f.server.URL+"/acme/missing", core.DefaultClient())
	var notFound *core.NotFoundError
	if _, err := missing.FetchVersions(ctx, "missing"); !errors.As(err, &notFound) {
		t.Errorf("repository: err = %v, want NotFoundError", err)
	}
	reg := f.registry(t)
	for _, ref := range []string{"9.9.9", "sha256:" + strings.Repeat("0", 64), "../escape", "sha256:short"} {
		if _, err := reg.FetchVersion(ctx, testRepo, ref); !errors.As(err, &notFound) {
			t.Errorf("version %q: err = %v, want NotFoundError", ref, err)
		}
	}
	if _, err := reg.FetchVersions(ctx, "other/name"); !errors.As(err, &notFound) {
		t.Errorf("another repository's name: err = %v, want NotFoundError", err)
	}
	if _, err := reg.FetchDependencies(ctx, testRepo, "sha256:"+strings.Repeat("0", 64)); !errors.As(err, &notFound) {
		t.Errorf("dependencies of a missing digest: err = %v, want NotFoundError", err)
	}
}

// A tag deleted between the list and the manifest request is left out.
func TestTagDeletedDuringListing(t *testing.T) {
	f := newFakeRegistry(t)
	f.push("1.0.0", ociImage(t, "1.0.0"))
	f.edit(func() { f.tags = append(f.tags, "gone") })
	versions, err := f.registry(t).FetchVersions(context.Background(), testRepo)
	if err != nil || len(versions) != 1 {
		t.Errorf("versions = %+v, err = %v", versions, err)
	}
}

func TestMalformedTagList(t *testing.T) {
	f := newFakeRegistry(t)
	f.tags = []string{"../../etc"}
	if _, err := f.registry(t).FetchVersions(context.Background(), testRepo); !errors.Is(err, ErrMalformed) {
		t.Errorf("err = %v, want ErrMalformed", err)
	}
}

func TestDependencies(t *testing.T) {
	f := newFakeRegistry(t)
	digest := f.push("1.0.0", ociImage(t, "1.0.0"))
	deps, err := f.registry(t).FetchDependencies(context.Background(), testRepo, digest)
	if err != nil || deps != nil {
		t.Errorf("deps = %+v, err = %v; want none", deps, err)
	}
}

func TestConfiguration(t *testing.T) {
	for _, tt := range []struct {
		url, baseURL, repository, purlHost string
	}{
		{"https://ghcr.io/acme/widget", "https://ghcr.io", "acme/widget", "ghcr.io"},
		{"ghcr.io/acme/widget/", "https://ghcr.io", "acme/widget", "ghcr.io"},
		{"http://localhost:5000/team/app", "http://localhost:5000", "team/app", "localhost:5000"},
		{"docker.io/library/alpine", "https://registry-1.docker.io", "library/alpine", "docker.io"},
		{"docker.io/alpine", "https://registry-1.docker.io", "library/alpine", "docker.io"},
		{"index.docker.io/bitnami/redis", "https://registry-1.docker.io", "bitnami/redis", "index.docker.io"},
	} {
		r := New(tt.url, nil)
		if r.configErr != nil || r.baseURL != tt.baseURL || r.repository != tt.repository || r.purlHost != tt.purlHost {
			t.Errorf("%s: baseURL %q, repository %q, host %q, err %v", tt.url, r.baseURL, r.repository, r.purlHost, r.configErr)
		}
	}
	for _, bad := range []string{"", "https://ghcr.io", "https://ghcr.io/", "ftp://ghcr.io/a/b", "https://ghcr.io/Acme/Widget",
		"https://ghcr.io/a/b?tag=1", "https://user:pw@ghcr.io/a/b", "https://ghcr.io/a//b"} {
		r := New(bad, nil)
		if _, err := r.FetchVersions(context.Background(), "b"); !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("%q: err = %v, want ErrInvalidConfig", bad, err)
		}
	}
}

func TestDockerHubShortName(t *testing.T) {
	r := New("docker.io/library/alpine", nil)
	for _, name := range []string{"alpine", "library/alpine"} {
		if err := r.checkName(name); err != nil {
			t.Errorf("checkName(%q) = %v", name, err)
		}
	}
}

func TestURLs(t *testing.T) {
	r := New("https://ghcr.io/acme/widget", nil)
	digest := "sha256:" + strings.Repeat("a", 64)
	if got, want := r.URLs().PURL("widget", digest),
		"pkg:oci/widget@sha256:"+strings.Repeat("a", 64)+"?repository_url=ghcr.io%2Facme%2Fwidget"; got != want {
		t.Errorf("PURL = %q, want %q", got, want)
	}
	if got := r.URLs().Registry("widget", digest); got != "https://ghcr.io/v2/acme/widget/manifests/"+digest {
		t.Errorf("Registry = %q", got)
	}
	if got := r.URLs().Download("widget", digest); got != "" {
		t.Errorf("Download = %q", got)
	}
}

func TestParseChallenges(t *testing.T) {
	got := parseChallenges(`Bearer realm="https://auth.docker.io/token",service="registry.docker.io",scope="repository:library/alpine:pull,push"`)
	want := []challenge{{scheme: "bearer", params: map[string]string{
		"realm": "https://auth.docker.io/token", "service": "registry.docker.io", "scope": "repository:library/alpine:pull,push",
	}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("one challenge = %+v", got)
	}
	got = parseChallenges(`Basic realm="a, b", charset=UTF-8, Bearer realm="https://auth.example/token" , service=reg`)
	want = []challenge{
		{scheme: "basic", params: map[string]string{"realm": "a, b", "charset": "UTF-8"}},
		{scheme: "bearer", params: map[string]string{"realm": "https://auth.example/token", "service": "reg"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("two challenges = %+v", got)
	}
	got = parseChallenges(`Bearer realm="a\"b"`)
	if len(got) != 1 || got[0].params["realm"] != `a"b` {
		t.Errorf("escaped quote: %+v", got)
	}
}

// Basic listed before Bearer in one field still gets an anonymous token.
func TestCombinedChallenge(t *testing.T) {
	f := newFakeRegistry(t)
	f.auth = "bearer"
	f.combined = true
	f.push("1.0.0", ociImage(t, "1.0.0"))
	if _, err := f.registry(t).FetchVersions(context.Background(), testRepo); err != nil {
		t.Fatalf("FetchVersions: %v", err)
	}
	if len(f.tokenRequests) != 1 {
		t.Errorf("token requests = %d, want 1", len(f.tokenRequests))
	}
}

// A credential the registry refuses is not kept for later requests.
func TestRefusedCredentialNotKept(t *testing.T) {
	f := newFakeRegistry(t)
	f.auth = "basic"
	f.tokenCreds = "robot:right"
	f.push("1.0.0", ociImage(t, "1.0.0"))
	host := strings.TrimPrefix(f.server.URL, "http://")
	reg := f.registry(t, client.WithOCICredentials(host, "robot", "wrong"))
	if _, err := reg.FetchVersions(context.Background(), testRepo); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("err = %v, want ErrUnauthorized", err)
	}
	if got := reg.authorization(); got != "" {
		t.Errorf("kept refused Authorization %q", got)
	}
}

func TestCredentialsAllowed(t *testing.T) {
	for _, tt := range []struct {
		registry, realm string
		want            bool
	}{
		{"https://reg.example/a/b", "https://auth.example/token", true},
		{"https://reg.example/a/b", "http://reg.example/token", false},
		{"https://reg.example/a/b", "http://auth.example/token", false},
		{"http://localhost:5000/a/b", "http://localhost:5000/token", true},
		{"http://127.0.0.1:5000/a/b", "http://127.0.0.1:5000/token", true},
		{"http://[::1]:5000/a/b", "http://[::1]:5000/token", true},
		{"http://localhost:5000/a/b", "http://auth.example/token", false},
		{"http://localhost:5000/a/b", "https://auth.example/token", true},
		// A remote registry over plain HTTP gets no credentials for any
		// realm: its challenge could have been rewritten on the way.
		{"http://reg.internal:5000/a/b", "http://reg.internal:5000/token", false},
		{"http://reg.internal:5000/a/b", "https://auth.example/token", false},
	} {
		realm, _ := url.Parse(tt.realm)
		if got := New(tt.registry, nil).credentialsAllowed(realm); got != tt.want {
			t.Errorf("registry %s, realm %s: %v, want %v", tt.registry, tt.realm, got, tt.want)
		}
	}
}

// A redirect from https to http on the same host would keep Authorization
// in net/http, so it is refused.
func TestRedirectDowngradeRefused(t *testing.T) {
	var plainAuth string
	var plainHits int
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		plainHits++
		plainAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"tags":[]}`))
	}))
	defer plain.Close()
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("robot:secret"))
	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != want {
			w.Header().Set("WWW-Authenticate", `Basic realm="reg"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		// Same hostname, plain http.
		http.Redirect(w, r, plain.URL+r.URL.RequestURI(), http.StatusFound)
	}))
	defer secure.Close()

	c := core.DefaultClient()
	c.MaxRetries = 0
	c.HTTPClient = secure.Client()
	host := strings.TrimPrefix(secure.URL, "https://")
	client.WithOCICredentials(host, "robot", "secret")(c)
	_, err := New(secure.URL+"/"+testRepo, c).FetchVersions(context.Background(), testRepo)
	if err == nil || plainHits != 0 || plainAuth != "" {
		t.Errorf("err = %v, plain http requests = %d with Authorization %q; want refused", err, plainHits, plainAuth)
	}
	if c.HTTPClient.CheckRedirect != nil {
		t.Error("the caller's http.Client was changed")
	}
}

// The guard checks each hop against the one before it: in an
// http -> https -> http chain the last hop is a downgrade too.
func TestMultiHopRedirectDowngradeRefused(t *testing.T) {
	var lastHits int
	last := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		lastHits++
		_, _ = w.Write([]byte(`{"tags":[]}`))
	}))
	defer last.Close()
	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, last.URL+r.URL.RequestURI(), http.StatusFound)
	}))
	defer secure.Close()
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("robot:secret"))
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != want {
			w.Header().Set("WWW-Authenticate", `Basic realm="reg"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		http.Redirect(w, r, secure.URL+r.URL.RequestURI(), http.StatusFound)
	}))
	defer first.Close()

	c := core.DefaultClient()
	c.MaxRetries = 0
	c.HTTPClient = secure.Client()
	client.WithOCICredentials(strings.TrimPrefix(first.URL, "http://"), "robot", "secret")(c)
	_, err := New(first.URL+"/"+testRepo, c).FetchVersions(context.Background(), testRepo)
	if err == nil || lastHits != 0 {
		t.Errorf("err = %v, requests after the downgrade = %d; want refused", err, lastHits)
	}
}

// Basic credentials go over plain HTTP only to a loopback registry.
func TestBasicOverPlainHTTPOnlyToLoopback(t *testing.T) {
	challenge := []string{`Basic realm="reg"`}
	for _, tt := range []struct {
		url, host string
		allowed   bool
	}{
		{"http://reg.internal:5000/a/b", "reg.internal:5000", false},
		{"https://reg.internal/a/b", "reg.internal", true},
		{"http://localhost:5000/a/b", "localhost:5000", true},
	} {
		c := core.DefaultClient()
		client.WithOCICredentials(tt.host, "robot", "secret")(c)
		auth, err := New(tt.url, c).authorize(context.Background(), challenge)
		if tt.allowed != (err == nil) || (err != nil && !errors.Is(err, ErrUnauthorized)) {
			t.Errorf("%s: auth %q, err %v; allowed = %v", tt.url, auth, err, tt.allowed)
		}
		if !tt.allowed && auth != "" {
			t.Errorf("%s: built Authorization %q", tt.url, auth)
		}
	}
}

// A plain HTTP remote registry whose challenge names an HTTPS realm gets an
// anonymous token request: the realm may come from someone on the path.
func TestRewrittenRealmGetsNoCredentials(t *testing.T) {
	var gotAuth string
	var hits int
	realm := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"token":"anon"}`))
	}))
	defer realm.Close()
	c := core.DefaultClient()
	c.HTTPClient = realm.Client()
	client.WithOCICredentials("reg.internal:5000", "robot", "secret")(c)
	reg := New("http://reg.internal:5000/acme/widget", c)
	token, err := reg.fetchToken(context.Background(), map[string]string{"realm": realm.URL + "/token"})
	if err != nil || token != "anon" || hits != 1 || gotAuth != "" {
		t.Errorf("token %q, err %v, requests %d, Authorization %q; want an anonymous request", token, err, hits, gotAuth)
	}
}

func TestTagLimit(t *testing.T) {
	f := newFakeRegistry(t)
	f.pageSize = 2
	for _, tag := range []string{"1", "2", "3", "4"} {
		f.push(tag, ociImage(t, tag))
	}
	reg := f.registry(t)
	reg.tagLimit = 4
	if _, err := reg.FetchVersions(context.Background(), testRepo); err != nil {
		t.Fatalf("at the limit: %v", err)
	}
	reg.tagLimit = 3
	if _, err := reg.FetchVersions(context.Background(), testRepo); !errors.Is(err, ErrTooLarge) {
		t.Errorf("over the limit: err = %v, want ErrTooLarge", err)
	}
}

func TestListingByteLimit(t *testing.T) {
	f := newFakeRegistry(t)
	size := 0
	for _, tag := range []string{"1", "2", "3"} {
		doc := ociImage(t, tag)
		size += len(doc.body)
		f.push(tag, doc)
	}
	reg := f.registry(t)
	reg.byteLimit = size
	if _, err := reg.FetchVersions(context.Background(), testRepo); err != nil {
		t.Fatalf("at the limit: %v", err)
	}
	reg.byteLimit = size - 1
	if _, err := reg.FetchVersions(context.Background(), testRepo); !errors.Is(err, ErrTooLarge) {
		t.Errorf("over the limit: err = %v, want ErrTooLarge", err)
	}
}

// A retry that fails for another reason than 401 leaves the credential
// already kept in place.
func TestFailedRetryKeepsCredential(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Basic old" {
			w.Header().Set("WWW-Authenticate", `Basic realm="reg"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	c := core.DefaultClient()
	c.MaxRetries = 0
	client.WithOCICredentials(strings.TrimPrefix(srv.URL, "http://"), "robot", "secret")(c)
	reg := New(srv.URL+"/"+testRepo, c)
	reg.keep("Basic old")
	if _, err := reg.FetchVersions(context.Background(), testRepo); err == nil {
		t.Fatal("want the 503")
	}
	if got := reg.authorization(); got != "Basic old" {
		t.Errorf("kept %q after a failed retry", got)
	}
}

// A 404 from the token service is not a missing repository or tag.
func TestTokenServiceNotFound(t *testing.T) {
	gone := httptest.NewServer(http.NotFoundHandler())
	defer gone.Close()
	f := newFakeRegistry(t)
	f.auth = "bearer"
	f.realm = gone.URL + "/token"
	f.push("1.0.0", ociImage(t, "1.0.0"))
	reg := f.registry(t)
	var notFound *core.NotFoundError
	var httpErr *core.HTTPError
	_, err := reg.FetchVersions(context.Background(), testRepo)
	if errors.As(err, &notFound) || !errors.Is(err, ErrTokenService) || !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusNotFound {
		t.Errorf("FetchVersions err = %v, want ErrTokenService wrapping a 404", err)
	}
	if _, err := reg.FetchVersion(context.Background(), testRepo, "1.0.0"); errors.As(err, &notFound) || !errors.Is(err, ErrTokenService) {
		t.Errorf("FetchVersion err = %v, want ErrTokenService", err)
	}
}

// After tags/list is redirected, a relative next link resolves against the
// page that answered.
func TestNextLinkAfterRedirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v2/"+testRepo+"/tags/list" && r.URL.Query().Get("last") == "":
			http.Redirect(w, r, "/v2/mirror/tags/list", http.StatusFound)
		case r.URL.Path == "/v2/"+testRepo+"/tags/list":
			_, _ = w.Write([]byte(`{"tags":["wrong"]}`))
		case r.URL.Query().Get("last") == "a":
			_, _ = w.Write([]byte(`{"tags":["b"]}`))
		default:
			w.Header().Set("Link", `<list?last=a>; rel="next"`)
			_, _ = w.Write([]byte(`{"tags":["a"]}`))
		}
	}))
	defer srv.Close()
	tags, err := New(srv.URL+"/"+testRepo, nil).listTags(context.Background())
	if err != nil || !reflect.DeepEqual(tags, []string{"a", "b"}) {
		t.Errorf("tags = %q, %v; want [a b]", tags, err)
	}
}

// A challenge from another host, reached by a redirect, is not answered with
// the registry's credentials.
func TestChallengeAfterRedirectRefused(t *testing.T) {
	var authSeen int
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			authSeen++
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="other"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer other.Close()
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.RequestURI(), http.StatusFound)
	}))
	defer reg.Close()
	c := core.DefaultClient()
	c.MaxRetries = 0
	client.WithOCICredentials(strings.TrimPrefix(reg.URL, "http://"), "robot", "secret")(c)
	_, err := New(reg.URL+"/"+testRepo, c).FetchVersions(context.Background(), testRepo)
	if !errors.Is(err, ErrUnauthorized) || authSeen != 0 {
		t.Errorf("err = %v, requests with Authorization to the other host = %d", err, authSeen)
	}
}

// Tags are resolved with HEAD, then each distinct digest is fetched once,
// so a Docker Hub listing does not spend a pull per tag.
func TestHeadResolvesTags(t *testing.T) {
	f := newFakeRegistry(t)
	f.auth = "bearer"
	one := f.push("a", ociImage(t, "1.0.0"))
	f.push("b", ociImage(t, "1.0.0"))
	two := f.push("c", ociImage(t, "2.0.0"))
	versions, err := f.registry(t).FetchVersions(context.Background(), testRepo)
	if err != nil || len(versions) != 2 {
		t.Fatalf("versions = %+v, err = %v", versions, err)
	}
	got := map[string]int{}
	for _, req := range f.manifestRequests {
		got[req]++
	}
	want := map[string]int{"HEAD a": 1, "HEAD b": 1, "HEAD c": 1, "GET " + one: 1, "GET " + two: 1}
	// A 401 challenge is answered before the fake records the request, so
	// each kind is counted once.
	if !reflect.DeepEqual(got, want) {
		t.Errorf("manifest requests = %v, want HEAD per tag and GET per digest", f.manifestRequests)
	}
}

// A registry that sends no Docker-Content-Digest on HEAD gets a GET by tag.
func TestHeadWithoutDigestFallsBack(t *testing.T) {
	f := newFakeRegistry(t)
	f.omitDigest = true
	f.push("a", ociImage(t, "1.0.0"))
	f.push("b", ociImage(t, "1.0.0"))
	versions, err := f.registry(t).FetchVersions(context.Background(), testRepo)
	if err != nil || len(versions) != 1 || !reflect.DeepEqual(versions[0].Metadata["tags"], []string{"a", "b"}) {
		t.Fatalf("versions = %+v, err = %v", versions, err)
	}
	want := []string{"GET a", "GET b", "HEAD a", "HEAD b"}
	got := append([]string(nil), f.manifestRequests...)
	sort.Strings(got)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("manifest requests = %v, want %v", got, want)
	}
}

// A redirect to another port on the same hostname would keep Authorization
// in net/http, so it is refused.
func TestRedirectToOtherPortRefused(t *testing.T) {
	var otherAuth int
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			otherAuth++
		}
		_, _ = w.Write([]byte(`{"tags":[]}`))
	}))
	defer other.Close()
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("robot:secret"))
	reg := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != want {
			w.Header().Set("WWW-Authenticate", `Basic realm="reg"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		http.Redirect(w, r, other.URL+r.URL.RequestURI(), http.StatusFound)
	}))
	defer reg.Close()
	c := core.DefaultClient()
	c.MaxRetries = 0
	c.HTTPClient = reg.Client() // httptest TLS servers share one certificate
	client.WithOCICredentials(strings.TrimPrefix(reg.URL, "https://"), "robot", "secret")(c)
	_, err := New(reg.URL+"/"+testRepo, c).FetchVersions(context.Background(), testRepo)
	if !errors.Is(err, ErrUnauthorized) || otherAuth != 0 {
		t.Errorf("err = %v, requests with Authorization on the other port = %d", err, otherAuth)
	}
}

// A redirect within the registry's origin keeps working with credentials.
func TestSameOriginRedirectWithCredentials(t *testing.T) {
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("robot:secret"))
	reg := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("Authorization") != want:
			w.Header().Set("WWW-Authenticate", `Basic realm="reg"`)
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/v2/"+testRepo+"/tags/list":
			http.Redirect(w, r, "/v2/mirror/tags/list", http.StatusFound)
		default:
			_, _ = w.Write([]byte(`{"tags":[]}`))
		}
	}))
	defer reg.Close()
	c := core.DefaultClient()
	c.MaxRetries = 0
	c.HTTPClient = reg.Client()
	client.WithOCICredentials(strings.TrimPrefix(reg.URL, "https://"), "robot", "secret")(c)
	if _, err := New(reg.URL+"/"+testRepo, c).FetchVersions(context.Background(), testRepo); err != nil {
		t.Errorf("same-origin redirect: %v", err)
	}
}

// A digest retired between the HEAD and the GET falls back to a GET by
// tag. A tag that is gone too is left out.
func TestRetiredDigestFallsBackToTag(t *testing.T) {
	f := newFakeRegistry(t)
	digest := f.push("moved", ociImage(t, "1.0.0"))
	retired := "sha256:" + strings.Repeat("e", 64)
	f.edit(func() {
		f.headDigest = map[string]string{"moved": retired, "deleted": retired}
		f.tags = append(f.tags, "deleted")
	})
	versions, err := f.registry(t).FetchVersions(context.Background(), testRepo)
	if err != nil || len(versions) != 1 || versions[0].Number != digest ||
		!reflect.DeepEqual(versions[0].Metadata["tags"], []string{"moved"}) {
		t.Fatalf("versions = %+v, err = %v", versions, err)
	}
	got := append([]string(nil), f.manifestRequests...)
	sort.Strings(got)
	want := []string{"GET deleted", "GET moved", "GET " + retired, "HEAD deleted", "HEAD moved"}
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("manifest requests = %v, want %v", got, want)
	}
}

// A token service outage keeps its status rather than reading as refused
// credentials.
func TestTokenServiceOutage(t *testing.T) {
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer down.Close()
	f := newFakeRegistry(t)
	f.auth = "bearer"
	f.realm = down.URL + "/token"
	f.push("1.0.0", ociImage(t, "1.0.0"))
	_, err := f.registry(t).FetchVersions(context.Background(), testRepo)
	var httpErr *core.HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusServiceUnavailable || errors.Is(err, ErrUnauthorized) {
		t.Errorf("err = %v, want an *HTTPError with 503", err)
	}
}

func TestMissingRequiredFields(t *testing.T) {
	f := newFakeRegistry(t)
	f.push("bare", manifestDoc{mediaType: MediaTypeOCIManifest, body: []byte(`{"schemaVersion":2}`)})
	f.push("null-layers", manifestDoc{mediaType: MediaTypeOCIManifest,
		body: []byte(`{"schemaVersion":2,"config":{"mediaType":"a","digest":"sha256:` + strings.Repeat("c", 64) + `","size":1},"layers":null}`)})
	f.push("empty-index", manifestDoc{mediaType: MediaTypeOCIIndex, body: []byte(`{"schemaVersion":2,"mediaType":"` + MediaTypeOCIIndex + `"}`)})
	f.push("no-config", manifestDoc{mediaType: MediaTypeDockerManifest, body: []byte(`{"schemaVersion":2,"layers":[]}`)})
	f.push("empty-layers", manifestDoc{mediaType: MediaTypeOCIManifest,
		body: []byte(`{"schemaVersion":2,"config":{"mediaType":"a","digest":"sha256:` + strings.Repeat("c", 64) + `","size":1},"layers":[]}`)})
	f.push("index-no-entries", manifestDoc{mediaType: MediaTypeOCIIndex, body: []byte(`{"schemaVersion":2,"manifests":[]}`)})
	cfg := `{"mediaType":"a","digest":"sha256:` + strings.Repeat("c", 64) + `","size":1}`
	for tag, body := range map[string]string{
		"shadowed-config": `{"schemaVersion":2,"config":` + cfg + `,"Config":null,"layers":[]}`,
		"shadowed-layers": `{"schemaVersion":2,"config":` + cfg + `,"layers":[],"Layers":null}`,
		"null-layer":      `{"schemaVersion":2,"config":` + cfg + `,"layers":[null]}`,
		"empty-layer":     `{"schemaVersion":2,"config":` + cfg + `,"layers":[{}]}`,
		"sizeless-config": `{"schemaVersion":2,"config":{"mediaType":"a","digest":"sha256:` + strings.Repeat("c", 64) + `"},"layers":[]}`,
		"bad-subject":     `{"schemaVersion":2,"config":` + cfg + `,"layers":[],"subject":{"mediaType":"a","size":1}}`,
		"zero-size-layer": `{"schemaVersion":2,"config":` + cfg + `,"layers":[{"mediaType":"a","digest":"sha256:` + strings.Repeat("d", 64) + `","size":0}]}`,
	} {
		f.push(tag, manifestDoc{mediaType: MediaTypeOCIManifest, body: []byte(body)})
	}
	f.push("null-entry", manifestDoc{mediaType: MediaTypeOCIIndex, body: []byte(`{"schemaVersion":2,"manifests":[null]}`)})
	// Case variants alone fill the decoded field but are not the field.
	f.push("variant-manifests", manifestDoc{mediaType: MediaTypeOCIIndex, body: []byte(`{"schemaVersion":2,"Manifests":[]}`)})
	f.push("variant-config", manifestDoc{mediaType: MediaTypeOCIManifest, body: []byte(`{"schemaVersion":2,"Config":` + cfg + `,"layers":[]}`)})
	f.push("variant-layers", manifestDoc{mediaType: MediaTypeOCIManifest, body: []byte(`{"schemaVersion":2,"config":` + cfg + `,"LAYERS":[]}`)})
	reg := f.registry(t)
	for _, tag := range []string{"bare", "null-layers", "empty-index", "no-config", "shadowed-config", "shadowed-layers",
		"null-layer", "empty-layer", "sizeless-config", "bad-subject", "null-entry",
		"variant-manifests", "variant-config", "variant-layers"} {
		if _, err := reg.FetchVersion(context.Background(), testRepo, tag); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: err = %v, want ErrMalformed", tag, err)
		}
	}
	for _, tag := range []string{"empty-layers", "index-no-entries", "zero-size-layer"} {
		if _, err := reg.FetchVersion(context.Background(), testRepo, tag); err != nil {
			t.Errorf("%s: %v", tag, err)
		}
	}
}

func TestConfigErrorsHideSecrets(t *testing.T) {
	for _, raw := range []string{
		"https://robot:s3cret@ghcr.io/acme/widget",
		"https://ghcr.io/acme/widget?token=s3cret",
		"https://ghcr.io/acme/widget#s3cret",
		"https://robot:s3cret@[::1",
		"ftp://robot:s3cret@ghcr.io/acme/widget",
	} {
		_, err := New(raw, nil).FetchVersions(context.Background(), "widget")
		if !errors.Is(err, ErrInvalidConfig) || strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "robot") {
			t.Errorf("%s: err = %v", raw, err)
		}
	}
}

func TestFirstTagsPageIsBounded(t *testing.T) {
	f := newFakeRegistry(t)
	f.push("1.0.0", ociImage(t, "1.0.0"))
	if _, err := f.registry(t).FetchVersions(context.Background(), testRepo); err != nil {
		t.Fatal(err)
	}
	if len(f.tagsQueries) == 0 || f.tagsQueries[0] != "n=100" {
		t.Errorf("tags/list queries = %q, want the first to ask for n=100", f.tagsQueries)
	}
}

// A PURL from an http registry reads back through the public helper.
func TestHTTPRegistryPURLRoundTrip(t *testing.T) {
	f := newFakeRegistry(t)
	digest := f.push("1.0.0", ociImage(t, "1.0.0"))
	p := f.registry(t).URLs().PURL("widget", digest)
	if !strings.Contains(p, "repository_url=http:%2F%2F") {
		t.Fatalf("PURL %q drops the http scheme", p)
	}
	v, err := core.FetchVersionFromPURL(context.Background(), p, nil)
	if err != nil || v.Number != digest {
		t.Errorf("FetchVersionFromPURL(%s) = %+v, %v", p, v, err)
	}
}

func TestManifestSizeLimit(t *testing.T) {
	f := newFakeRegistry(t)
	big := ociImage(t, strings.Repeat("x", maxManifestSize))
	f.push("big", big)
	c := core.DefaultClient()
	c.MaxRetries = 0
	c.MaxResponseSize = 2 * maxManifestSize
	if _, err := New(f.url(), c).FetchVersion(context.Background(), testRepo, "big"); !errors.Is(err, ErrMalformed) {
		t.Errorf("err = %v, want ErrMalformed", err)
	}
}
