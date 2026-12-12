package repoindex

import (
	"errors"
	"reflect"
	"testing"
)

const testRepomd = `<?xml version="1.0" encoding="UTF-8"?>
<repomd xmlns="http://linux.duke.edu/metadata/repo" xmlns:rpm="http://linux.duke.edu/metadata/rpm">
  <revision>1733400000</revision>
  <data type="primary">
    <checksum type=" SHA256 ">ABCD</checksum>
    <open-checksum type="sha256">ffff</open-checksum>
    <location href="repodata/abcd-primary.xml.zst"/>
    <size>1234</size>
    <open-size>5678</open-size>
  </data>
  <data type="filelists">
    <checksum type="sha512"> ef01 </checksum>
    <location href="repodata/ef01-filelists.xml.gz"/>
    <size>99</size>
  </data>
  <data type="updateinfo">
    <location href="repodata/updateinfo.xml.xz"/>
  </data>
</repomd>`

func TestParseRepomd(t *testing.T) {
	m, err := ParseRepomd([]byte(testRepomd))
	if err != nil {
		t.Fatalf("ParseRepomd: %v", err)
	}
	want := []RepomdData{
		{Type: "primary", Href: "repodata/abcd-primary.xml.zst", ChecksumType: "sha256", Checksum: "abcd", Size: 1234},
		{Type: "filelists", Href: "repodata/ef01-filelists.xml.gz", ChecksumType: "sha512", Checksum: "ef01", Size: 99},
		{Type: "updateinfo", Href: "repodata/updateinfo.xml.xz"},
	}
	if !reflect.DeepEqual(m.Data, want) {
		t.Errorf("Data = %+v, want %+v", m.Data, want)
	}

	if d, ok := m.ByType("primary"); !ok || d != want[0] {
		t.Errorf("ByType(primary) = %+v, %v", d, ok)
	}
	if d, ok := m.ByHref("repodata/ef01-filelists.xml.gz"); !ok || d != want[1] {
		t.Errorf("ByHref(filelists) = %+v, %v", d, ok)
	}
	if d, ok := m.ByType("other"); ok {
		t.Errorf("ByType(other) = %+v, want none", d)
	}
	if d, ok := m.ByHref("repodata/missing.xml.gz"); ok {
		t.Errorf("ByHref(missing) = %+v, want none", d)
	}
}

func TestParseRepomdEmpty(t *testing.T) {
	m, err := ParseRepomd([]byte(`<repomd></repomd>`))
	if err != nil {
		t.Fatalf("ParseRepomd: %v", err)
	}
	if len(m.Data) != 0 {
		t.Errorf("Data = %+v, want none", m.Data)
	}
	if _, ok := m.ByType("primary"); ok {
		t.Error("ByType found an entry in an empty repomd.xml")
	}
}

func TestParseRepomdMalformed(t *testing.T) {
	for name, data := range map[string]string{
		"not xml":  "<html>",
		"bad size": `<repomd><data type="primary"><size>big</size></data></repomd>`,
	} {
		if _, err := ParseRepomd([]byte(data)); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: err = %v, want ErrMalformed", name, err)
		}
	}
}
