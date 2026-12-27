package apk

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"time"

	"github.com/git-pkgs/archives/adb"
)

// Field IDs of the index schema, from apk-tools' apk_adb.h.
const (
	indexPackages    = 2
	indexPkgnameSpec = 3

	infoName             = 1
	infoVersion          = 2
	infoHashes           = 3
	infoDescription      = 4
	infoArch             = 5
	infoLicense          = 6
	infoOrigin           = 7
	infoMaintainer       = 8
	infoURL              = 9
	infoRepoCommit       = 10
	infoBuildTime        = 11
	infoInstalledSize    = 12
	infoFileSize         = 13
	infoProviderPriority = 14
	infoDepends          = 15
	infoProvides         = 16
	infoReplaces         = 17
	infoInstallIf        = 18
	infoRecommends       = 19

	depName    = 1
	depVersion = 2
	depMatch   = 3
)

// Bits of a dependency's match field.
const (
	matchEqual    = 1
	matchLess     = 2
	matchGreater  = 4
	matchFuzzy    = 8
	matchConflict = 16
)

// Memory charged to maxIndexSize for each value, on top of its text.
const (
	recordCost     = 512
	dependencyCost = 32
)

// parseIndexV3 reads a Packages.adb and its pkgname-spec, which is empty if
// the index has none. Signatures are not verified.
func parseIndexV3(data []byte) (records []record, spec string, err error) {
	r, err := adb.NewReader(bytes.NewReader(data), adb.Options{MaxDecompressedBytes: maxIndexSize})
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w", ErrMalformedIndex, err)
	}
	defer func() { _ = r.Close() }()
	if r.Schema() != adb.SchemaIndex {
		return nil, "", fmt.Errorf("%w: ADB schema %#x is not an index", ErrMalformedIndex, uint32(r.Schema()))
	}
	for {
		block, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, "", fmt.Errorf("%w: %w", ErrMalformedIndex, err)
		}
		if block.Type != adb.BlockSignature {
			return nil, "", fmt.Errorf("%w: data block in an index", ErrMalformedIndex)
		}
	}

	d := &decoder{budget: maxIndexSize}
	index := d.object(r.Root())
	spec = d.text(index.Field(indexPkgnameSpec))
	packages := d.array(index.Field(indexPackages))
	for i := 0; i < packages.Len() && d.err == nil; i++ {
		d.charge(recordCost)
		rec := d.record(d.object(packages.Item(i)))
		if d.err == nil && (rec.name == "" || rec.version == "") {
			d.err = fmt.Errorf("package %d has no name or version", i+1)
		}
		records = append(records, rec)
	}
	if d.err != nil {
		return nil, "", fmt.Errorf("%w: %w", ErrMalformedIndex, d.err)
	}
	return records, spec, nil
}

// decoder reads values until the first error, after which it returns zero
// values. Packages can share values, so a small index can describe a very
// large one. The budget bounds what is copied out of it.
type decoder struct {
	budget int64
	err    error
}

func (d *decoder) charge(size int) {
	if d.budget -= int64(size); d.budget < 0 && d.err == nil {
		d.err = fmt.Errorf("index larger than %d bytes", maxIndexSize)
	}
}

func (d *decoder) keep(err error) {
	if d.err == nil {
		d.err = err
	}
}

func (d *decoder) object(v adb.Value) adb.Object {
	o, err := v.Object()
	d.keep(err)
	return o
}

func (d *decoder) array(v adb.Value) adb.Array {
	a, err := v.Array()
	d.keep(err)
	return a
}

func (d *decoder) text(v adb.Value) string {
	b, err := v.Bytes()
	d.keep(err)
	d.charge(len(b))
	if d.err != nil {
		return ""
	}
	return string(b)
}

func (d *decoder) number(v adb.Value) int64 {
	n, err := v.Uint()
	d.keep(err)
	if n > math.MaxInt64 {
		d.keep(fmt.Errorf("number %d is out of range", n))
		return 0
	}
	return int64(n)
}

func (d *decoder) record(info adb.Object) record {
	rec := record{
		name:             d.text(info.Field(infoName)),
		version:          d.text(info.Field(infoVersion)),
		arch:             d.text(info.Field(infoArch)),
		description:      d.text(info.Field(infoDescription)),
		url:              d.text(info.Field(infoURL)),
		license:          d.text(info.Field(infoLicense)),
		maintainer:       d.text(info.Field(infoMaintainer)),
		origin:           d.text(info.Field(infoOrigin)),
		size:             d.number(info.Field(infoFileSize)),
		installedSize:    d.number(info.Field(infoInstalledSize)),
		providerPriority: d.number(info.Field(infoProviderPriority)),
		depends:          d.dependencies(info.Field(infoDepends)),
		provides:         d.dependencies(info.Field(infoProvides)),
		replaces:         d.dependencies(info.Field(infoReplaces)),
		installIf:        d.dependencies(info.Field(infoInstallIf)),
		recommends:       d.dependencies(info.Field(infoRecommends)),
	}
	commit := d.text(info.Field(infoRepoCommit))
	d.charge(hex.EncodedLen(len(commit)))
	if d.err == nil {
		rec.commit = hex.EncodeToString([]byte(commit))
	}
	if built := info.Field(infoBuildTime); !built.IsNull() {
		rec.buildTime = time.Unix(d.number(built), 0).UTC()
	}
	rec.setHash([]byte(d.text(info.Field(infoHashes))))
	return rec
}

// setHash records a v3 package hash, whose length names its algorithm. None
// covers the whole file: it is the control section of a v2 package or the ADB
// block of a v3 one, for which apk-tools never uses SHA-1.
func (rec *record) setHash(hash []byte) {
	sum := checksum{Covers: coversMetadata}
	switch len(hash) {
	case sha1Size:
		// The C: field of a v2 index holds the same value in this form.
		rec.checksum = "Q1" + base64.StdEncoding.EncodeToString(hash)
		sum.Algorithm, sum.Covers = algorithmSHA1, coversControl
	case sha256Size:
		sum.Algorithm = "sha256"
	case sha512Size:
		sum.Algorithm = "sha512"
	default:
		return
	}
	sum.Hex = hex.EncodeToString(hash)
	rec.sum = sum
}

// dependencies returns the text form a v2 index uses, such as "zlib>=1.3".
func (d *decoder) dependencies(v adb.Value) []string {
	list := d.array(v)
	var deps []string
	for i := 0; i < list.Len() && d.err == nil; i++ {
		d.charge(dependencyCost)
		dep := d.object(list.Item(i))
		name, version, match := d.text(dep.Field(depName)), d.text(dep.Field(depVersion)), d.number(dep.Field(depMatch))
		if d.err != nil {
			break
		}
		if name == "" {
			d.err = errors.New("dependency without a name")
			break
		}
		if version != "" {
			operator, ok := matchOperator(match)
			if !ok {
				d.err = fmt.Errorf("dependency %s has unknown match %#x", name, match)
				break
			}
			name += operator + version
		}
		if match&matchConflict != 0 {
			name = "!" + name
		}
		deps = append(deps, name)
	}
	return deps
}

func matchOperator(match int64) (operator string, ok bool) {
	switch match &^ matchConflict {
	case 0, matchEqual: // equal is left out of the index
		return "=", true
	case matchLess:
		return "<", true
	case matchLess | matchEqual:
		return "<=", true
	case matchLess | matchEqual | matchFuzzy:
		return "<~", true
	case matchFuzzy, matchFuzzy | matchEqual:
		return "~", true
	case matchGreater | matchEqual:
		return ">=", true
	case matchGreater | matchEqual | matchFuzzy:
		return ">~", true
	case matchGreater:
		return ">", true
	case matchLess | matchGreater:
		return "><", true
	default:
		return "", false
	}
}
