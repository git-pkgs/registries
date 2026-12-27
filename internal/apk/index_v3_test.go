package apk

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/git-pkgs/archives/adb"
	"github.com/git-pkgs/registries/internal/core"
)

func v3Fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// fileServer serves files by path. The returned function lists the requests.
func fileServer(t *testing.T, files map[string][]byte) (baseURL string, requests func() string) {
	t.Helper()
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		body, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	return server.URL, func() string { return strings.Join(seen, ", ") }
}

func fetchVersions(t *testing.T, reg *Registry, name string) []core.Version {
	t.Helper()
	versions, err := reg.FetchVersions(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	return versions
}

func TestV3SignedIndex(t *testing.T) {
	base, requests := fileServer(t, map[string][]byte{
		"/main/x86_64/" + indexV3: v3Fixture(t, "x86_64.adb"),
		"/main/x86_64/" + indexV2: buildIndex(t, "P:tool\nV:0.1-r0\n"),
	})
	reg := New(base+"/main/x86_64", core.DefaultClient())

	versions := fetchVersions(t, reg, "alpine/tool")
	if len(versions) != 2 || versions[0].Number != "1.2.3-r10" || versions[1].Number != "1.2.3-r9" {
		t.Fatalf("versions = %+v", versions)
	}
	v := versions[0]
	if v.Licenses != "MIT" || !v.PublishedAt.Equal(time.Unix(1704164645, 0)) || v.Integrity != "" {
		t.Errorf("version = %+v", v)
	}
	for key, want := range map[string]any{
		"arch":               "x86_64",
		"description":        "APK v3 index fixture",
		"url":                "https://example.com/tool",
		"maintainer":         "Test Person <test@example.com>",
		"origin":             "tool-src",
		"commit":             "0123456789abcdef0123456789abcdef01234567",
		"size":               int64(468),
		"installed_size":     int64(0),
		"provider_priority":  int64(10),
		"checksum":           nil,
		"checksum_algorithm": "sha256",
		"checksum_covers":    "metadata",
	} {
		if v.Metadata[key] != want {
			t.Errorf("Metadata[%s] = %#v, want %#v", key, v.Metadata[key], want)
		}
	}
	if hash, _ := v.Metadata["checksum_hex"].(string); len(hash) != 64 {
		t.Errorf("checksum_hex = %q", hash)
	}
	for key, want := range map[string]string{
		"depends":    "busybox>=1.36 lib<2 lib2<=2 lib3>3 lib4=4 !oldtool pc:zlib~1.3 so:libtool.so.1",
		"provides":   "cmd:tool=1.2.3-r10 tool-virtual",
		"replaces":   "oldtool",
		"install_if": "docs tool-base=1.2.3-r10",
		"recommends": "tool-doc",
	} {
		if got, _ := v.Metadata[key].([]string); strings.Join(got, " ") != want {
			t.Errorf("%s = %v, want %s", key, got, want)
		}
	}
	a := v.Artifacts[0]
	if a.URL != base+"/main/x86_64/tool-1.2.3-r10.apk" || a.Filename != "tool-1.2.3-r10.apk" || a.Size != 468 || a.Metadata["arch"] != "x86_64" {
		t.Errorf("artifact = %+v", a)
	}

	// Only the name, version, architecture and license are set.
	minimal := versions[1]
	if !minimal.PublishedAt.IsZero() || minimal.Metadata["provider_priority"] != nil || minimal.Metadata["recommends"] != nil {
		t.Errorf("minimal version = %+v", minimal)
	}

	// noarch suits any architecture, so the artifact does not name one.
	doc := fetchVersions(t, reg, "tool-doc")[0]
	if doc.Metadata["arch"] != "noarch" || doc.Artifacts[0].Metadata["arch"] != nil {
		t.Errorf("noarch version = %+v", doc)
	}

	deps, err := reg.FetchDependencies(context.Background(), "tool", "1.2.3-r10")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range deps {
		got = append(got, d.Name+"|"+d.Requirements)
	}
	if want := "busybox|>=1.36 lib|<2 lib2|<=2 lib3|>3 lib4|=4 pc:zlib|~1.3 libtool|"; strings.Join(got, " ") != want {
		t.Errorf("dependencies = %v, want %s", got, want)
	}

	pkg, err := reg.FetchPackage(context.Background(), "alpine/tool")
	if err != nil || pkg.Namespace != "alpine" || pkg.LatestVersion != "1.2.3-r10" || pkg.Homepage != "https://example.com/tool" {
		t.Errorf("package = %+v, %v", pkg, err)
	}
	maintainers, err := reg.FetchMaintainers(context.Background(), "tool")
	if err != nil || len(maintainers) != 1 || maintainers[0].Email != "test@example.com" {
		t.Errorf("maintainers = %+v, %v", maintainers, err)
	}
	var notFound *core.NotFoundError
	if _, err := reg.FetchVersions(context.Background(), "alpine/missing"); !errors.As(err, &notFound) {
		t.Errorf("missing package: err = %v", err)
	}
	if _, err := reg.FetchDependencies(context.Background(), "tool", "1.2.3"); !errors.As(err, &notFound) {
		t.Errorf("missing version: err = %v", err)
	}
	if want := "HEAD /main/x86_64/Packages.adb, GET /main/x86_64/Packages.adb"; requests() != want {
		t.Errorf("requests = %s, want %s", requests(), want)
	}
}

func TestV3UnsignedIndex(t *testing.T) {
	base, requests := fileServer(t, map[string][]byte{"/base/packages.adb": v3Fixture(t, "aarch64.adb")})
	reg := New(base+"/base/packages.adb", core.DefaultClient())

	// The registry does not know where packages are until it reads the index.
	if got := reg.URLs().Download("tool", "1.2.3-r10"); got != "" {
		t.Errorf("Download before loading = %q", got)
	}
	a := fetchVersions(t, reg, "tool")[0].Artifacts[0]
	want := base + "/base/tool-1.2.3-r10.apk"
	if a.URL != want || a.Metadata["arch"] != "aarch64" {
		t.Errorf("artifact = %+v, want %s", a, want)
	}
	if got := reg.URLs().Download("alpine/tool", "1.2.3-r10"); got != want {
		t.Errorf("Download = %q, want %s", got, want)
	}
	if requests() != "GET /base/packages.adb" {
		t.Errorf("requests = %s", requests())
	}
	if got := reg.URLs().PURL("tool", ""); !strings.HasSuffix(got, "%2Fbase%2Fpackages.adb") {
		t.Errorf("PURL = %q, want the index URL kept", got)
	}
}

func TestV3IndexUsesSuppliedHTTPClient(t *testing.T) {
	index := v3Fixture(t, "x86_64.adb")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write(index)
	}))
	defer server.Close()

	client := core.DefaultClient()
	client.HTTPClient = &http.Client{Transport: tokenTransport{base: http.DefaultTransport}}
	fetchVersions(t, New(server.URL+"/x86_64", client), "tool")
}

// indexBuilder encodes an ADB index. Values are returned as tagged slots.
type indexBuilder struct{ tree []byte }

func (b *indexBuilder) node(tag uint32, data []byte) uint32 {
	if b.tree == nil {
		b.tree = make([]byte, 8)
	}
	offset := len(b.tree)
	b.tree = append(b.tree, data...)
	b.tree = append(b.tree, make([]byte, -len(b.tree)&7)...)
	return tag<<28 | uint32(offset)
}

func (b *indexBuilder) text(s string) uint32 {
	return b.node(0xa, append(binary.LittleEndian.AppendUint32(nil, uint32(len(s))), s...))
}

func (b *indexBuilder) number(n uint64) uint32 {
	return b.node(0x3, binary.LittleEndian.AppendUint64(nil, n))
}

func (b *indexBuilder) object(fields ...uint32) uint32 {
	data := binary.LittleEndian.AppendUint32(nil, uint32(len(fields)+1))
	for _, field := range fields {
		data = binary.LittleEndian.AppendUint32(data, field)
	}
	return b.node(0xe, data)
}

// info encodes a package with the given fields, keyed by ID.
func (b *indexBuilder) info(fields map[int]uint32) uint32 {
	slots := make([]uint32, infoRecommends)
	for id, value := range fields {
		slots[id-1] = value
	}
	return b.object(slots...)
}

func (b *indexBuilder) build(spec string, packages ...uint32) []byte {
	var specValue uint32
	if spec != "" {
		specValue = b.text(spec)
	}
	return b.file("indx", b.object(0, b.object(packages...), specValue))
}

func (b *indexBuilder) file(schema string, root uint32) []byte {
	binary.LittleEndian.PutUint32(b.tree[4:], root)
	return append([]byte("ADB."+schema), adbBlock(0, b.tree)...)
}

func adbBlock(blockType uint32, payload []byte) []byte {
	block := append(binary.LittleEndian.AppendUint32(nil, blockType<<30|uint32(len(payload)+4)), payload...)
	return append(block, make([]byte, -len(block)&7)...)
}

// onePackage is an index with curl 1.0-r0 for x86_64.
func onePackage(spec, hash string) []byte {
	b := &indexBuilder{}
	return b.build(spec, b.info(map[int]uint32{
		infoName: b.text("curl"), infoVersion: b.text("1.0-r0"), infoArch: b.text("x86_64"), infoHashes: b.text(hash),
	}))
}

func TestV3Hashes(t *testing.T) {
	for _, tt := range []struct{ hash, checksum, algorithm, covers string }{
		{"\x25\xef\x42\xc2\xde\x0e\x98\x4c\xa2\x48\x65\x86\xb5\x87\xce\x54\x2a\xef\x81\x61", "Q1Je9Cwt4OmEyiSGWGtYfOVCrvgWE=", "sha1", "control"},
		{strings.Repeat("a", 32), "", "sha256", "metadata"},
		{strings.Repeat("a", 64), "", "sha512", "metadata"},
		{"unknown", "", "", ""},
	} {
		records, _, err := parseIndexV3(onePackage("", tt.hash))
		if err != nil {
			t.Fatal(err)
		}
		if rec := records[0]; rec.checksum != tt.checksum || rec.sum.Algorithm != tt.algorithm || rec.sum.Covers != tt.covers {
			t.Errorf("hash of %d bytes = %q %+v", len(tt.hash), rec.checksum, rec.sum)
		}
	}
}

func TestV3PackageLocations(t *testing.T) {
	const (
		archDir  = "/main/x86_64/Packages.adb"
		plainDir = "/repo/Packages.adb"
	)
	for name, tt := range map[string]struct {
		index string // path of the index
		exact bool
		spec  string
		want  string // relative to the server unless absolute
	}{
		"directory, no spec":            {archDir, false, "", "/main/x86_64/curl-1.0-r0.apk"},
		"directory, architecture":       {archDir, false, "${arch}/${name}-${version}.apk", "/main/x86_64/curl-1.0-r0.apk"},
		"directory, file only":          {archDir, false, "${name}_${version}.apk", "/main/curl_1.0-r0.apk"},
		"directory, hash prefix":        {archDir, false, "pool/${hash:4}/${name}-${version}.apk", "/main/pool/6161/curl-1.0-r0.apk"},
		"exact, architecture directory": {archDir, true, "x86_64/${name}-${version}.apk", "/main/x86_64/curl-1.0-r0.apk"},
		"exact, architecture variable":  {archDir, true, "${arch}/${name}-${version}.apk", "/main/x86_64/curl-1.0-r0.apk"},
		"exact, file only":              {archDir, true, "${name}_${version}.apk", "/main/x86_64/curl_1.0-r0.apk"},
		"exact, other directory":        {plainDir, true, "${arch}/${name}-${version}.apk", "/repo/x86_64/curl-1.0-r0.apk"},
		"root directory":                {"/Packages.adb", false, "${name}_${version}.apk", "/curl_1.0-r0.apk"},
	} {
		t.Run(name, func(t *testing.T) {
			base, _ := fileServer(t, map[string][]byte{tt.index: onePackage(tt.spec, strings.Repeat("a", 32))})
			url := base + tt.index
			if !tt.exact {
				url = base + strings.TrimSuffix(path.Dir(tt.index), "/")
			}
			reg := New(url, core.DefaultClient())
			a := fetchVersions(t, reg, "curl")[0].Artifacts[0]
			if a.URL != base+tt.want || a.Filename != path.Base(tt.want) {
				t.Errorf("artifact = %+v, want %s", a, base+tt.want)
			}
			if got := reg.URLs().Download("alpine/curl", "1.0-r0"); got != a.URL {
				t.Errorf("Download = %q, want %s", got, a.URL)
			}
			if tt.spec != "" && reg.URLs().Download("curl", "2.0-r0") != "" {
				t.Error("Download returned a URL for a version the index does not have")
			}
		})
	}
}

func TestV3ExactIndexPURL(t *testing.T) {
	base, _ := fileServer(t, map[string][]byte{"/repo/Packages.adb": onePackage("${name}_${version}.apk", "")})
	reg := New(base+"/repo/Packages.adb", core.DefaultClient())
	purl, err := url.Parse(reg.URLs().PURL("alpine/curl", "1.0-r0"))
	if err != nil {
		t.Fatal(err)
	}
	again := New(purl.Query().Get("repository_url"), core.DefaultClient())
	want := base + "/repo/curl_1.0-r0.apk"
	for _, r := range []*Registry{reg, again} {
		if a := fetchVersions(t, r, "curl")[0].Artifacts[0]; a.URL != want {
			t.Errorf("URL = %q, want %q", a.URL, want)
		}
	}
}

func TestV3ProbeWithoutHead(t *testing.T) {
	index := v3Fixture(t, "x86_64.adb")
	for _, tt := range []struct {
		status  int // of a GET for the v3 index
		version string
	}{
		{http.StatusOK, "1.2.3-r10"},
		{http.StatusNotFound, "0.1-r0"},
		{http.StatusForbidden, "0.1-r0"},
		{http.StatusUnauthorized, ""},
		{http.StatusInternalServerError, ""},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodHead:
				w.WriteHeader(http.StatusMethodNotAllowed)
			case strings.HasSuffix(r.URL.Path, "/"+indexV2):
				_, _ = w.Write(buildIndex(t, "P:tool\nV:0.1-r0\n"))
			case tt.status == http.StatusOK:
				_, _ = w.Write(index)
			default:
				w.WriteHeader(tt.status)
			}
		}))
		client := core.DefaultClient()
		client.MaxRetries = 0
		versions, err := New(server.URL+"/x86_64", client).FetchVersions(context.Background(), "tool")
		server.Close()

		var httpErr *core.HTTPError
		switch {
		case tt.version == "":
			if !errors.As(err, &httpErr) || httpErr.StatusCode != tt.status {
				t.Errorf("GET %d: err = %v, want that status", tt.status, err)
			}
		case err != nil || versions[0].Number != tt.version:
			t.Errorf("GET %d: versions = %+v, %v, want %s", tt.status, versions, err, tt.version)
		}
	}
}

func TestNewWithoutSlash(t *testing.T) {
	for _, baseURL := range []string{"", "packages.adb", indexV2} {
		if reg := New(baseURL, core.DefaultClient()); reg.indexURL != "" || reg.dirURL != baseURL {
			t.Errorf("New(%q) = %q, %q", baseURL, reg.dirURL, reg.indexURL)
		}
	}
}

func TestV3AbsoluteLocation(t *testing.T) {
	base, _ := fileServer(t, map[string][]byte{
		"/x86_64/Packages.adb": onePackage("https://cdn.example.com/pool/${name}-${version}.apk", ""),
	})
	reg := New(base+"/x86_64", core.DefaultClient())
	if a := fetchVersions(t, reg, "curl")[0].Artifacts[0]; a.URL != "https://cdn.example.com/pool/curl-1.0-r0.apk" {
		t.Errorf("artifact = %+v", a)
	}
	// Resolvers trust Download but check the hosts of artifact URLs.
	if got := reg.URLs().Download("curl", "1.0-r0"); got != "" {
		t.Errorf("Download = %q, want empty", got)
	}
}

func TestV3UnsafePackageValues(t *testing.T) {
	loc, err := newLocation("${arch}/${name}-${version}.apk", "https://example.com/main/x86_64", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := loc.url(record{name: "curl", version: "1.0", arch: "x86_64"}); !ok || got != "https://example.com/main/x86_64/curl-1.0.apk" {
		t.Fatalf("url = %q, %v", got, ok)
	}
	for _, rec := range []record{
		{name: "../../other", version: "1.0", arch: "x86_64"},
		{name: "sub/curl", version: "1.0", arch: "x86_64"},
		{name: "curl", version: "1.0/../../x", arch: "x86_64"},
		{name: "curl", version: "1.0", arch: ".."},
		{name: "curl", version: "1.0?x", arch: "x86_64"},
		{name: "curl", version: "1.0%2f", arch: "x86_64"},
		{name: "curl", version: "1.0"},
	} {
		if got, ok := loc.url(rec); ok {
			t.Errorf("%+v gives URL %s", rec, got)
		}
	}
}

func TestV3MalformedIndexes(t *testing.T) {
	signed := v3Fixture(t, "x86_64.adb")
	withInfo := func(fields func(b *indexBuilder) map[int]uint32) []byte {
		b := &indexBuilder{}
		info := map[int]uint32{infoName: b.text("curl"), infoVersion: b.text("1.0-r0")}
		for id, value := range fields(b) {
			info[id] = value
		}
		return b.build("", b.info(info))
	}
	withDependency := func(name string, match uint64) []byte {
		return withInfo(func(b *indexBuilder) map[int]uint32 {
			return map[int]uint32{infoDepends: b.object(b.object(b.text(name), b.text("1"), b.number(match)))}
		})
	}
	other := &indexBuilder{}
	valid := onePackage("", "")
	corrupt := bytes.Clone(signed)
	corrupt[8] ^= 0xff

	for name, data := range map[string][]byte{
		"empty":                  nil,
		"not ADB":                []byte("not an index"),
		"a v2 index":             buildIndex(t, "P:curl\nV:1.0-r0\n"),
		"corrupt compression":    corrupt,
		"truncated tree":         valid[:len(valid)-8],
		"truncated signature":    append(bytes.Clone(valid), adbBlock(1, []byte("signature"))[:8]...),
		"data block":             append(bytes.Clone(valid), adbBlock(2, []byte("12345678"))...),
		"package schema":         other.file("pckg", other.object(0)),
		"no name":                withInfo(func(*indexBuilder) map[int]uint32 { return map[int]uint32{infoName: 0} }),
		"no version":             withInfo(func(*indexBuilder) map[int]uint32 { return map[int]uint32{infoVersion: 0} }),
		"number as text":         withInfo(func(b *indexBuilder) map[int]uint32 { return map[int]uint32{infoURL: b.number(1)} }),
		"size out of range":      withInfo(func(b *indexBuilder) map[int]uint32 { return map[int]uint32{infoFileSize: b.number(1 << 63)} }),
		"dependency, no name":    withDependency("", 1),
		"dependency, bad match":  withDependency("lib", 32),
		"spec, unknown variable": onePackage("${origin}/${name}.apk", ""),
		"spec, unterminated":     onePackage("${name", ""),
		"spec, bad length":       onePackage("${name:x}.apk", ""),
		"spec, parent directory": onePackage("../${name}-${version}.apk", ""),
		"spec, absolute path":    onePackage("/${name}-${version}.apk", ""),
		"spec, query":            onePackage("${name}-${version}.apk?token", ""),
		"spec, other scheme":     onePackage("file://host/${name}-${version}.apk", ""),
		"spec, no host":          onePackage("https:///${name}-${version}.apk", ""),
	} {
		t.Run(name, func(t *testing.T) {
			base, _ := fileServer(t, map[string][]byte{"/x86_64/Packages.adb": data})
			_, err := New(base+"/x86_64", core.DefaultClient()).FetchVersions(context.Background(), "curl")
			if !errors.Is(err, ErrMalformedIndex) {
				t.Errorf("err = %v, want ErrMalformedIndex", err)
			}
		})
	}
}

func TestV3IndexLimits(t *testing.T) {
	// Every slot points at the same package, so the file is small.
	b := &indexBuilder{}
	info := b.info(map[int]uint32{infoName: b.text("curl"), infoVersion: b.text("1.0-r0"), infoDescription: b.text(strings.Repeat("a", 1<<20))})
	packages := make([]uint32, 100)
	for i := range packages {
		packages[i] = info
	}
	if _, _, err := parseIndexV3(b.build("", packages...)); !errors.Is(err, ErrMalformedIndex) || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("shared values: err = %v, want a size error", err)
	}

	b = &indexBuilder{}
	info = b.info(map[int]uint32{infoName: b.text("a"), infoVersion: b.text("1")})
	packages = make([]uint32, maxIndexSize/recordCost+1)
	for i := range packages {
		packages[i] = info
	}
	if _, _, err := parseIndexV3(b.build("", packages...)); !errors.Is(err, ErrMalformedIndex) || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("many packages: err = %v, want a size error", err)
	}

	// The commit is kept as hex, which is twice as long.
	b = &indexBuilder{}
	info = b.info(map[int]uint32{infoName: b.text("a"), infoVersion: b.text("1"), infoRepoCommit: b.text(strings.Repeat("a", maxIndexSize*5/8))})
	if _, _, err := parseIndexV3(b.build("", info)); !errors.Is(err, ErrMalformedIndex) || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("commit: err = %v, want a size error", err)
	}

	huge := append([]byte("ADB.indx"), binary.LittleEndian.AppendUint32(nil, maxIndexSize+8)...)
	if _, _, err := parseIndexV3(huge); !errors.Is(err, adb.ErrDecompressLimit) {
		t.Errorf("declared size: err = %v, want ErrDecompressLimit", err)
	}
}

func TestV3MatchOperators(t *testing.T) {
	want := map[int64]string{0: "=", 1: "=", 2: "<", 3: "<=", 4: ">", 5: ">=", 6: "><", 8: "~", 9: "~", 11: "<~", 13: ">~", 17: "=", 18: "<"}
	for match := range int64(64) {
		operator, ok := matchOperator(match)
		if wantOperator, known := want[match&^matchConflict]; ok != known || operator != wantOperator {
			t.Errorf("match %d = %q, %v, want %q", match, operator, ok, wantOperator)
		}
	}
}
