package repoindex

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestParseDebianRelease(t *testing.T) {
	data := "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA256\n\n" +
		"Suite: oldstable-updates\nCodename: bookworm-updates\n" +
		"Valid-Until: Sat, 30 Nov 2026 08:12:45 UTC\n" +
		"Architectures: all amd64\nMD5Sum:\n 0123 12 main/binary-amd64/Packages.xz\n 4567 3 main/binary-arm64/Packages\n" +
		"SHA256:\n ABCD     12 main/binary-amd64/Packages.xz\n ef01 0 main/binary-all/Packages\n" +
		"- Dash-Escaped: kept\n" +
		"-----BEGIN PGP SIGNATURE-----\n\niQIz\n-----END PGP SIGNATURE-----\n" +
		// Text after the signature isn't signed, and is not read.
		"Codename: unsigned\nSHA256:\n 9999 1 main/binary-amd64/Packages\n"
	rel, err := ParseDebianRelease([]byte(data))
	if err != nil {
		t.Fatalf("ParseDebianRelease: %v", err)
	}
	if rel.Suite != "oldstable-updates" || rel.Codename != "bookworm-updates" || rel.ValidUntil != "Sat, 30 Nov 2026 08:12:45 UTC" {
		t.Errorf("suite, codename, valid until = %q, %q, %q", rel.Suite, rel.Codename, rel.ValidUntil)
	}
	want := []DebianFile{
		{Path: "main/binary-amd64/Packages.xz", SHA256: "abcd", Size: 12},
		{Path: "main/binary-all/Packages", SHA256: "ef01", Size: 0},
	}
	if !reflect.DeepEqual(rel.SHA256, want) {
		t.Errorf("SHA256 = %+v, want %+v", rel.SHA256, want)
	}
	if f, ok := rel.File("main/binary-all/Packages"); !ok || f != want[1] {
		t.Errorf("File(main/binary-all/Packages) = %+v, %v", f, ok)
	}
	for _, path := range []string{"main/binary-arm64/Packages", "main/binary-amd64/Packages"} {
		if f, ok := rel.File(path); ok {
			t.Errorf("File(%s) = %+v, want none: it is listed only outside the SHA256 section", path, f)
		}
	}
}

// Field names are matched without regard to case, entries may be indented
// with a tab, and an unsigned Release may use CRLF line endings.
func TestParseDebianReleaseFormatting(t *testing.T) {
	for name, data := range map[string]string{
		"lower case field": "codename: bookworm\nsha256:\n abcd 12 main/binary-amd64/Packages.xz\n",
		"tab indent":       "Codename: bookworm\nSHA256:\n\tabcd\t12\tmain/binary-amd64/Packages.xz\n",
		"crlf":             "Codename: bookworm\r\nSHA256:\r\n abcd 12 main/binary-amd64/Packages.xz\r\n",
		"clearsigned crlf": "-----BEGIN PGP SIGNED MESSAGE-----\r\nHash: SHA256\r\n\r\n" +
			"Codename: bookworm\r\nSHA256:\r\n abcd 12 main/binary-amd64/Packages.xz\r\n" +
			"-----BEGIN PGP SIGNATURE-----\r\n\r\niQIz\r\n-----END PGP SIGNATURE-----\r\n",
	} {
		rel, err := ParseDebianRelease([]byte(data))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		want := []DebianFile{{Path: "main/binary-amd64/Packages.xz", SHA256: "abcd", Size: 12}}
		if rel.Codename != "bookworm" || !reflect.DeepEqual(rel.SHA256, want) {
			t.Errorf("%s: codename %q, SHA256 %+v", name, rel.Codename, rel.SHA256)
		}
	}
}

func TestParseDebianReleaseDuplicatePath(t *testing.T) {
	rel, err := ParseDebianRelease([]byte("SHA256:\n aaaa 1 main/Contents-amd64\n bbbb 2 main/i18n/Index\n cccc 3 main/Contents-amd64\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := []DebianFile{
		{Path: "main/Contents-amd64", SHA256: "cccc", Size: 3},
		{Path: "main/i18n/Index", SHA256: "bbbb", Size: 2},
	}
	if !reflect.DeepEqual(rel.SHA256, want) {
		t.Errorf("SHA256 = %+v, want %+v", rel.SHA256, want)
	}
	if f, _ := rel.File("main/Contents-amd64"); f != want[0] {
		t.Errorf("File = %+v, want the last entry", f)
	}
}

// File reads the SHA256 slice as it is now, so a caller may trim or
// reorder it after parsing.
func TestDebianReleaseFileAfterSliceChange(t *testing.T) {
	rel, err := ParseDebianRelease([]byte("SHA256:\n aaaa 1 main/a\n bbbb 2 main/b\n cccc 3 main/c\n"))
	if err != nil {
		t.Fatal(err)
	}
	rel.SHA256 = rel.SHA256[1:]
	if f, ok := rel.File("main/c"); !ok || f.SHA256 != "cccc" {
		t.Errorf("after trimming: File(main/c) = %+v, %v", f, ok)
	}
	if f, ok := rel.File("main/a"); ok {
		t.Errorf("after trimming: File(main/a) = %+v, want none", f)
	}
	rel.SHA256[0], rel.SHA256[1] = rel.SHA256[1], rel.SHA256[0]
	if f, ok := rel.File("main/b"); !ok || f.SHA256 != "bbbb" {
		t.Errorf("after reordering: File(main/b) = %+v, %v", f, ok)
	}
}

// File works on a DebianRelease built by the caller too.
func TestDebianReleaseFileWithoutIndex(t *testing.T) {
	rel := &DebianRelease{SHA256: []DebianFile{{Path: "main/binary-amd64/Packages", SHA256: "abcd", Size: 1}}}
	if f, ok := rel.File("main/binary-amd64/Packages"); !ok || f.SHA256 != "abcd" {
		t.Errorf("File = %+v, %v", f, ok)
	}
	if _, ok := rel.File("main/binary-arm64/Packages"); ok {
		t.Error("found a path that is not listed")
	}
}

// A clearsigned file without its header separator or signature is not
// read as an empty Release, which would leave the indexes unchecked.
func TestParseDebianReleaseBrokenEnvelope(t *testing.T) {
	for name, data := range map[string]string{
		"no blank line": "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA256\nCodename: bookworm\n",
		"no signature":  "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA256\n\nCodename: bookworm\n",
	} {
		if _, err := ParseDebianRelease([]byte(data)); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: err = %v, want ErrMalformed", name, err)
		}
	}
}

func TestParseDebianReleaseMalformedEntry(t *testing.T) {
	for _, entry := range []string{
		" abcd notasize main/binary-amd64/Packages",
		" abcd -1 main/binary-amd64/Packages",
		" abcd 12 main/binary-amd64/Packages extra",
		" abcd 12",
	} {
		if _, err := ParseDebianRelease([]byte("SHA256:\n" + entry + "\n")); !errors.Is(err, ErrMalformed) {
			t.Errorf("%q: err = %v, want ErrMalformed", entry, err)
		}
	}
}

func TestParseDebianReleaseLongLine(t *testing.T) {
	data := "Description: " + strings.Repeat("x", maxReleaseLine) + "\n"
	if _, err := ParseDebianRelease([]byte(data)); !errors.Is(err, ErrMalformed) {
		t.Errorf("err = %v, want ErrMalformed", err)
	}
}
