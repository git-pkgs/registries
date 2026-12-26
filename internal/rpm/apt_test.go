package rpm

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // as older branches list it
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/git-pkgs/registries/internal/core"
	"golang.org/x/crypto/blake2b"
)

// tags are the values of an rpm header: a string, a []string or a []uint32.
type tags map[uint32]any

// encodeHeader builds an rpm header the way rpm stores it.
func encodeHeader(values tags) []byte {
	var index, store bytes.Buffer
	keys := make([]uint32, 0, len(values))
	for tag := range values {
		keys = append(keys, tag)
	}
	slices.Sort(keys)
	put := func(tag uint32, kind, offset, count int) {
		for _, v := range []uint32{tag, uint32(kind), uint32(offset), uint32(count)} {
			index.Write(binary.BigEndian.AppendUint32(nil, v))
		}
	}
	for _, tag := range keys {
		switch value := values[tag].(type) {
		case string:
			kind := typeString
			if tag == tagSummary {
				kind = typeI18NString
			}
			put(tag, kind, store.Len(), 1)
			store.WriteString(value + "\x00")
		case []string:
			put(tag, typeStringArray, store.Len(), len(value))
			for _, s := range value {
				store.WriteString(s + "\x00")
			}
		case []uint32:
			for store.Len()%4 != 0 {
				store.WriteByte(0)
			}
			put(tag, typeInt32, store.Len(), len(value))
			for _, v := range value {
				store.Write(binary.BigEndian.AppendUint32(nil, v))
			}
		}
	}
	out := append(slices.Clone(headerMagic), 0, 0, 0, 0)
	out = binary.BigEndian.AppendUint32(out, uint32(len(values)))
	out = binary.BigEndian.AppendUint32(out, uint32(store.Len()))
	return append(append(out, index.Bytes()...), store.Bytes()...)
}

// encodePackage builds a package file around a header. The signature's store
// is not a multiple of 8 bytes, so it is followed by padding.
func encodePackage(values tags) []byte {
	out := append(slices.Clone(leadMagic), make([]byte, rpmLeadSize-len(leadMagic))...)
	signature := encodeHeader(tags{1000: "sig"})
	out = append(append(out, signature...), 0, 0, 0, 0)
	return append(append(out, encodeHeader(values)...), "payload"...)
}

// As in ALT Linux p10, with an epoch, a requirement with an epoch and a
// repeated requirement added.
var (
	altCurl = tags{
		tagName: "curl", tagVersion: "8.12.0", tagRelease: "alt4", tagArch: "x86_64", tagEpoch: []uint32{1},
		tagSummary:   "Gets a file from a FTP, GOPHER or HTTP server",
		tagPackager:  "Nikita Shmatko <nash@altlinux.org>",
		tagSourceRPM: "curl-8.12.0-alt4.src.rpm",
		tagBuildTime: []uint32{1795070553}, tagSize: []uint32{578012},
		tagRequireName: []string{
			"libcurl", "/bin/sh", "libc.so.6(GLIBC_2.34)(64bit)", "libssl.so.3", "rpmlib(PayloadIsXz)",
			"openssl", "ca-certificates", "ca-certificates", "zlib", "libpsl",
		},
		tagRequireVersion: []string{
			"8.12.0-alt4:p10+366011.100.3.1", "", "", "set:kiVZ", "",
			"0:3.1.7-alt1", "", "", "1:1.2-alt1", "0.21",
		},
		tagRequireFlags: []uint32{senseEqual | 1<<14, 0, 0, senseGreater | senseEqual, 0,
			senseGreater | senseEqual, 0, 0, senseLess, senseLess | senseEqual},
		tagAptFileName: "curl-8.12.0-alt4.x86_64.rpm", tagAptDirectory: "RPMS.classic",
		tagAptFileSize: []uint32{251497}, tagAptMD5: "AA", tagAptBLAKE2b: "F5D00F",
	}
	altCurlDebug = tags{
		tagName: "curl-debuginfo", tagVersion: "8.12.0", tagRelease: "alt4", tagArch: "x86_64",
		// Written in KOI8-R, as in some old packages.
		tagPackager:    "\xf7\xc9\xd4\xc1\xcc\xc9\xca <v@altlinux.org>",
		tagAptFileName: "curl-debuginfo-8.12.0-alt4.x86_64.rpm", tagAptDirectory: "RPMS.debuginfo",
		tagAptMD5: "bb",
	}
)

func withTags(base, extra tags) tags {
	out := tags{}
	for _, values := range []tags{base, extra} {
		for tag, value := range values {
			out[tag] = value
		}
	}
	return out
}

func newAptRepo(t *testing.T) (*repo, string) {
	t.Helper()
	r := &repo{files: map[string][]byte{
		"base/pkglist.classic.xz":   compress(t, ".xz", string(encodeHeader(altCurl))),
		"base/pkglist.debuginfo.xz": compress(t, ".xz", string(encodeHeader(altCurlDebug))),
		"RPMS.classic/curl-8.12.0-alt4.x86_64.rpm": encodePackage(withTags(altCurl, tags{
			tagLicense: "MIT", tagURL: "http://curl.haxx.se",
		})),
	}}
	r.setRelease("MD5Sum", "BLAKE2b")
	return r, r.serve(t)
}

// setRelease writes base/release with the given checksum sections for the
// pkglists the repository has.
func (r *repo) setRelease(sections ...string) {
	var b strings.Builder
	b.WriteString("Origin: ALT Linux Team\nLabel: p10\nComponents: classic debuginfo\nDescription: ALT Linux p10\n")
	for _, section := range sections {
		b.WriteString(section + ":\n")
		for _, name := range []string{"base/pkglist.classic.xz", "base/pkglist.debuginfo.xz"} {
			data := r.files[name]
			sum := md5.Sum(data) //nolint:gosec // as listed
			value := hex.EncodeToString(sum[:])
			if section == "BLAKE2b" {
				sum := blake2b.Sum512(data)
				value = hex.EncodeToString(sum[:])
			}
			// The uncompressed list isn't served, as on ALT's mirrors.
			fmt.Fprintf(&b, " 00 1 %s\n %s %d %s\n", strings.TrimSuffix(name, ".xz"), value, len(data), name)
		}
		b.WriteString(" 00 137 base/release.classic\n 00 1 base/srclist.classic.xz\n")
	}
	b.WriteString("-----BEGIN PGP SIGNATURE-----\n\n not=a checksum entry\n-----END PGP SIGNATURE-----\n")
	r.files["base/release"] = []byte(b.String())
}

func TestAptRepository(t *testing.T) {
	rp, base := newAptRepo(t)
	r := New(base+"?distro=alt-p10", core.DefaultClient())
	ctx := context.Background()

	pkg, err := r.FetchPackage(ctx, "alt/curl")
	if err != nil {
		t.Fatal(err)
	}
	wantPackage := &core.Package{
		Name:          "curl",
		Namespace:     "alt",
		Description:   "Gets a file from a FTP, GOPHER or HTTP server",
		Homepage:      "http://curl.haxx.se",
		Licenses:      "MIT",
		LatestVersion: "8.12.0-alt4",
		Metadata:      map[string]any{"epoch": "1", "source_rpm": "curl-8.12.0-alt4.src.rpm"},
	}
	if !reflect.DeepEqual(pkg, wantPackage) {
		t.Errorf("FetchPackage() =\n%+v\nwant\n%+v", pkg, wantPackage)
	}

	versions, err := r.FetchVersions(ctx, "curl")
	if err != nil {
		t.Fatal(err)
	}
	wantVersions := []core.Version{{
		Number:      "8.12.0-alt4",
		PublishedAt: time.Unix(1795070553, 0).UTC(),
		Licenses:    "MIT",
		Artifacts: []core.Artifact{{
			URL:       base + "/RPMS.classic/curl-8.12.0-alt4.x86_64.rpm",
			Filename:  "curl-8.12.0-alt4.x86_64.rpm",
			Integrity: "blake2b-f5d00f",
			Size:      251497,
			Metadata:  map[string]any{"arch": "x86_64", "epoch": "1", "distro": "alt-p10"},
		}},
		Metadata: map[string]any{
			"epoch":          "1",
			"source_rpm":     "curl-8.12.0-alt4.src.rpm",
			"packager":       "Nikita Shmatko <nash@altlinux.org>",
			"installed_size": int64(578012),
		},
	}}
	if !reflect.DeepEqual(versions, wantVersions) {
		t.Errorf("FetchVersions() =\n%+v\nwant\n%+v", versions, wantVersions)
	}

	deps, err := r.FetchDependencies(ctx, "curl", "8.12.0-alt4")
	if err != nil {
		t.Fatal(err)
	}
	wantDeps := []core.Dependency{
		{Name: "libcurl", Requirements: "= 8.12.0-alt4", Scope: core.Runtime},
		{Name: "openssl", Requirements: ">= 3.1.7-alt1", Scope: core.Runtime},
		{Name: "ca-certificates", Scope: core.Runtime},
		{Name: "zlib", Requirements: "< 1:1.2-alt1", Scope: core.Runtime},
		{Name: "libpsl", Requirements: "<= 0.21", Scope: core.Runtime},
	}
	if !reflect.DeepEqual(deps, wantDeps) {
		t.Errorf("FetchDependencies() =\n%+v\nwant\n%+v", deps, wantDeps)
	}

	// The other component, without reading its package file.
	maintainers, err := r.FetchMaintainers(ctx, "curl-debuginfo")
	if err != nil {
		t.Fatal(err)
	}
	if len(maintainers) != 1 || !strings.HasSuffix(maintainers[0].Name, " <v@altlinux.org>") ||
		strings.ToValidUTF8(maintainers[0].Name, "") != maintainers[0].Name {
		t.Errorf("FetchMaintainers() = %+v", maintainers)
	}

	wantRequests := []string{
		"repodata/repomd.xml", "base/release", "base/pkglist.classic.xz", "base/pkglist.debuginfo.xz",
		"RPMS.classic/curl-8.12.0-alt4.x86_64.rpm",
	}
	if !reflect.DeepEqual(rp.requests, wantRequests) {
		t.Errorf("requests = %v, want %v", rp.requests, wantRequests)
	}
}

func TestAptChecksums(t *testing.T) {
	other := func(t *testing.T) []byte {
		return compress(t, ".xz", string(encodeHeader(withTags(altCurl, tags{tagVersion: "8.13.0"}))))
	}
	tests := map[string]struct {
		change func(*testing.T, *repo)
		want   error
	}{
		"both":     {func(_ *testing.T, r *repo) {}, nil},
		"MD5 only": {func(_ *testing.T, r *repo) { r.setRelease("MD5Sum") }, nil},
		"MD5 only, wrong": {func(t *testing.T, r *repo) {
			r.setRelease("MD5Sum")
			r.files["base/pkglist.classic.xz"] = other(t)
		}, ErrChecksumMismatch},
		"BLAKE2b wrong": {func(t *testing.T, r *repo) {
			r.files["base/pkglist.classic.xz"] = other(t)
		}, ErrChecksumMismatch},
		"BLAKE2b wrong, MD5 right": {func(t *testing.T, r *repo) {
			r.setRelease("BLAKE2b")
			listed := r.files["base/release"]
			r.files["base/pkglist.classic.xz"] = other(t)
			r.setRelease("MD5Sum")
			r.files["base/release"] = append(r.files["base/release"][:bytes.Index(r.files["base/release"], []byte("-----"))], listed...)
		}, ErrChecksumMismatch},
		"size wrong": {func(_ *testing.T, r *repo) {
			size := fmt.Sprintf(" %d base/pkglist.classic.xz", len(r.files["base/pkglist.classic.xz"]))
			r.files["base/release"] = bytes.ReplaceAll(r.files["base/release"], []byte(size), []byte(" 9 base/pkglist.classic.xz"))
		}, ErrChecksumMismatch},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			rp, base := newAptRepo(t)
			test.change(t, rp)
			_, err := New(base, core.DefaultClient()).FetchPackage(context.Background(), "curl")
			if !errors.Is(err, test.want) {
				t.Errorf("err = %v, want %v", err, test.want)
			}
		})
	}
}

func TestAptReleaseErrors(t *testing.T) {
	for name, release := range map[string]string{
		"no lists":                  "Origin: ALT Linux Team\nBLAKE2b:\n 00 1 base/srclist.classic.xz\n",
		"no path":                   "BLAKE2b:\n 00 1\n",
		"no size":                   "BLAKE2b:\n 00 big base/pkglist.classic.xz\n",
		"dot segments":              "BLAKE2b:\n 00 1 base/pkglist.classic/../../x.xz\n",
		"html":                      "<html><body>Welcome</body></html>\n",
		"only a digest":             "BLAKE2b:\n",
		"two checksums of one list": "BLAKE2b:\n 00 1 base/pkglist.classic.xz\n 01 1 base/pkglist.classic.xz\n",
		"two sizes of one list":     "BLAKE2b:\n 00 1 base/pkglist.classic.xz\n 00 2 base/pkglist.classic.xz\n",
		"BLAKE2b of the uncompressed list only": "MD5Sum:\n 00 1 base/pkglist.classic.xz\n" +
			"BLAKE2b:\n 00 1 base/pkglist.classic\n",
		"BLAKE2b of one component only": "MD5Sum:\n 00 1 base/pkglist.classic.xz\n 00 1 base/pkglist.debuginfo.xz\n" +
			"BLAKE2b:\n 00 1 base/pkglist.classic.xz\n",
	} {
		t.Run(name, func(t *testing.T) {
			rp, base := newAptRepo(t)
			rp.files["base/release"] = []byte(release)
			_, err := New(base, core.DefaultClient()).FetchPackage(context.Background(), "curl")
			if !errors.Is(err, ErrMalformedMetadata) {
				t.Errorf("err = %v, want ErrMalformedMetadata", err)
			}
		})
	}
}

// The limit is on the pkglists together, not on each of them.
func TestAptDecompressedLimit(t *testing.T) {
	classic, debuginfo := int64(len(encodeHeader(altCurl))), int64(len(encodeHeader(altCurlDebug)))
	for name, test := range map[string]struct {
		limit int64
		over  bool
	}{
		"at the limit":            {classic + debuginfo, false},
		"one byte over":           {classic + debuginfo - 1, true},
		"each is under the limit": {max(classic, debuginfo), true},
		"used up by the first":    {classic, true},
		"first over":              {classic - 1, true},
	} {
		t.Run(name, func(t *testing.T) {
			_, base := newAptRepo(t)
			r := New(base, core.DefaultClient())
			r.maxPrimarySize = test.limit
			_, err := r.FetchMaintainers(context.Background(), "curl-debuginfo")
			if !test.over {
				if err != nil {
					t.Error(err)
				}
				return
			}
			if !errors.Is(err, ErrMalformedMetadata) || !strings.Contains(err.Error(), "decompresses to more than") {
				t.Errorf("err = %v, want ErrMalformedMetadata naming the limit", err)
			}
		})
	}
}

func TestAptListedTwice(t *testing.T) {
	rp, base := newAptRepo(t)
	// Every section again, as if base/release listed each pkglist twice.
	release := rp.files["base/release"]
	sums := release[bytes.Index(release, []byte("MD5Sum:")):bytes.Index(release, []byte("-----"))]
	rp.files["base/release"] = append(slices.Clone(sums), release...)
	if _, err := New(base, core.DefaultClient()).FetchMaintainers(context.Background(), "curl"); err != nil {
		t.Fatal(err)
	}
	want := []string{"repodata/repomd.xml", "base/release", "base/pkglist.classic.xz", "base/pkglist.debuginfo.xz"}
	if !reflect.DeepEqual(rp.requests, want) {
		t.Errorf("requests = %v, want %v", rp.requests, want)
	}
}

func TestAptMalformedPkglist(t *testing.T) {
	good := encodeHeader(altCurl)
	huge := slices.Clone(good)
	binary.BigEndian.PutUint32(huge[12:], maxHeaderStore)
	tooMany := slices.Clone(good)
	binary.BigEndian.PutUint32(tooMany[8:], maxHeaderEntries+1)
	outside := encodeHeader(tags{tagName: "curl", tagVersion: "1"})
	binary.BigEndian.PutUint32(outside[headerIntroSize+8:], 1<<31)
	manyValues := encodeHeader(tags{tagName: "curl", tagVersion: "1",
		tagRequireName: strings.Split(strings.Repeat(",", maxHeaderValues), ",")})

	// 1000 summaries more, all of them the one string.
	repeated := encodeHeader(tags{tagName: "curl", tagVersion: "1", tagSummary: strings.Repeat("x", 1000)})
	entries := int(binary.BigEndian.Uint32(repeated[8:]))
	end := headerIntroSize + entries*headerEntrySize
	repeated = slices.Insert(repeated, end, bytes.Repeat(repeated[end-headerEntrySize:end], 1000)...)
	binary.BigEndian.PutUint32(repeated[8:], uint32(entries+1000))

	for name, list := range map[string][]byte{
		"not a header":         []byte("<html><body>Not found</body></html>"),
		"cut in the intro":     good[:10],
		"cut in the data":      good[:len(good)-5],
		"trailing data":        append(slices.Clone(good), "more"...),
		"store past the end":   huge,
		"too many entries":     tooMany,
		"value past the store": outside,
		"too many values":      manyValues,
		"one value many times": repeated,
		"text as a number":     encodeHeader(tags{tagName: "curl", tagVersion: []uint32{1}}),
		"number as text":       encodeHeader(tags{tagName: "curl", tagVersion: "1", tagEpoch: "1"}),
		"no version":           encodeHeader(tags{tagName: "curl"}),
	} {
		t.Run(name, func(t *testing.T) {
			rp, base := newAptRepo(t)
			rp.files["base/pkglist.classic.xz"] = compress(t, ".xz", string(list))
			rp.setRelease("BLAKE2b")
			_, err := New(base, core.DefaultClient()).FetchDependencies(context.Background(), "curl", "8.12.0-alt4")
			if !errors.Is(err, ErrMalformedMetadata) {
				t.Errorf("err = %v, want ErrMalformedMetadata", err)
			}
		})
	}
}

func TestAptPackageFileErrors(t *testing.T) {
	const file = "RPMS.classic/curl-8.12.0-alt4.x86_64.rpm"
	largeSignature := encodePackage(altCurl)
	binary.BigEndian.PutUint32(largeSignature[rpmLeadSize+12:], maxHeaderStore+1)
	for name, body := range map[string][]byte{
		"another package":      encodePackage(altCurlDebug),
		"another version":      encodePackage(withTags(altCurl, tags{tagRelease: "alt5"})),
		"not a package":        []byte(strings.Repeat("<html>", 50)),
		"cut short":            encodePackage(altCurl)[:200],
		"cut in the signature": encodePackage(altCurl)[:rpmLeadSize+headerIntroSize+10],
		"cut in the padding":   encodePackage(altCurl)[:rpmLeadSize+headerIntroSize+headerEntrySize+len("sig\x00")+1],
		"signature too large":  largeSignature,
		"license unread":       encodePackage(withTags(altCurl, tags{tagLicense: []uint32{1}})),
		"empty":                {},
	} {
		t.Run(name, func(t *testing.T) {
			rp, base := newAptRepo(t)
			rp.files[file] = body
			r := New(base, core.DefaultClient())
			if _, err := r.FetchPackage(context.Background(), "curl"); !errors.Is(err, ErrMalformedMetadata) {
				t.Errorf("err = %v, want ErrMalformedMetadata", err)
			}
			// Tried again next time.
			rp.mu.Lock()
			rp.files[file] = encodePackage(withTags(altCurl, tags{tagLicense: "MIT"}))
			rp.mu.Unlock()
			if pkg, err := r.FetchPackage(context.Background(), "curl"); err != nil || pkg.Licenses != "MIT" {
				t.Errorf("FetchPackage() = %+v, %v", pkg, err)
			}
		})
	}

	rp, base := newAptRepo(t)
	delete(rp.files, file)
	if _, err := New(base, core.DefaultClient()).FetchVersions(context.Background(), "curl"); !isNotFound(err) {
		t.Errorf("missing package file: err = %v, want a 404", err)
	}
}

func TestNeitherKindOfRepository(t *testing.T) {
	rp, base := newAptRepo(t)
	delete(rp.files, "base/release")
	_, err := New(base, core.DefaultClient()).FetchPackage(context.Background(), "curl")
	if !isNotFound(err) || !strings.Contains(err.Error(), repomdPath) {
		t.Errorf("err = %v, want the 404 for %s", err, repomdPath)
	}
}
