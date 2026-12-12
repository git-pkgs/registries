package repoindex_test

import (
	"fmt"
	"log"

	"github.com/git-pkgs/registries/repoindex"
)

func ExampleParseDebianRelease() {
	release := []byte("Codename: bookworm\n" +
		"SHA256:\n" +
		" 1f2e3d 4096 main/binary-amd64/Packages.xz\n" +
		" 4c5b6a 16384 main/binary-amd64/Packages.gz\n")

	rel, err := repoindex.ParseDebianRelease(release)
	if err != nil {
		log.Fatal(err)
	}
	if f, ok := rel.File("main/binary-amd64/Packages.xz"); ok {
		fmt.Println(rel.Codename, f.SHA256, f.Size)
	}
	// Output: bookworm 1f2e3d 4096
}

func ExampleParseRepomd() {
	repomd := []byte(`<repomd>
  <data type="primary">
    <checksum type="sha256">abcd</checksum>
    <location href="repodata/abcd-primary.xml.zst"/>
  </data>
  <data type="filelists">
    <checksum type="sha256">ef01</checksum>
    <location href="repodata/ef01-filelists.xml.zst"/>
  </data>
</repomd>`)

	m, err := repoindex.ParseRepomd(repomd)
	if err != nil {
		log.Fatal(err)
	}
	primary, _ := m.ByType("primary")
	fmt.Println(primary.Href)
	if d, ok := m.ByHref("repodata/ef01-filelists.xml.zst"); ok {
		fmt.Println(d.Type, d.ChecksumType, d.Checksum)
	}
	// Output:
	// repodata/abcd-primary.xml.zst
	// filelists sha256 ef01
}
