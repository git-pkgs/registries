package rpm

import (
	"bufio"
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // the only checksum older branches list
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/git-pkgs/registries/internal/core"
	"golang.org/x/crypto/blake2b"
)

// An apt-rpm repository, as ALT Linux publishes them, has no repodata/.
// base/release lists the checksums of its indexes, and there is one
// base/pkglist.<component>.xz per component: the rpm headers of its packages
// one after the other, cut down to the tags apt needs.
const (
	aptReleasePath = "base/release"
	pkglistPrefix  = "base/pkglist."
	pkglistSuffix  = ".xz"

	// The limits rpm itself puts on a header.
	maxHeaderEntries = 1<<16 - 1
	maxHeaderStore   = 1<<28 - 1
	// maxHeaderValues bounds the values of a tag read here. The longest are
	// the requirements, a few hundred in the ALT branches.
	maxHeaderValues = 1 << 16

	headerIntroSize = 16
	headerEntrySize = 16
	rpmLeadSize     = 96
	signatureAlign  = 8
)

// Header tags, and those apt-rpm adds to the headers in a pkglist.
const (
	tagName           = 1000
	tagVersion        = 1001
	tagRelease        = 1002
	tagEpoch          = 1003
	tagSummary        = 1004
	tagBuildTime      = 1006
	tagSize           = 1009
	tagLicense        = 1014
	tagPackager       = 1015
	tagURL            = 1020
	tagArch           = 1022
	tagSourceRPM      = 1044
	tagRequireFlags   = 1048
	tagRequireName    = 1049
	tagRequireVersion = 1050

	tagAptFileName  = 1000000
	tagAptFileSize  = 1000001
	tagAptMD5       = 1000005
	tagAptBLAKE2b   = 1000009
	tagAptDirectory = 1000010
)

// Header value types.
const (
	typeInt32       = 4
	typeString      = 6
	typeStringArray = 8
	typeI18NString  = 9
)

// Comparison bits of a requirement's flags.
const (
	senseLess    = 1 << 1
	senseGreater = 1 << 2
	senseEqual   = 1 << 3
)

var (
	headerMagic = []byte{0x8e, 0xad, 0xe8, 0x01}
	leadMagic   = []byte{0xed, 0xab, 0xee, 0xdb}
)

// parseAptRelease returns the pkglist of each component base/release lists.
// Branches up to p9 list MD5 checksums only; newer ones BLAKE2b as well, which
// then has to cover every pkglist. One listed more than once is returned once.
func parseAptRelease(data []byte) ([]*indexFile, error) {
	var blake2bFiles, md5Files []*indexFile
	listed := map[string]map[string]*indexFile{"BLAKE2b": {}, "MD5Sum": {}} // by section and path
	section, hasBLAKE2b := "", false
	for line := range strings.Lines(string(data)) {
		line = strings.TrimRight(line, "\r\n")
		if strings.HasPrefix(line, "-----BEGIN PGP SIGNATURE") {
			break
		}
		if !strings.HasPrefix(line, " ") {
			section, _, _ = strings.Cut(line, ":")
			hasBLAKE2b = hasBLAKE2b || section == "BLAKE2b"
			continue
		}
		if listed[section] == nil {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 { //nolint:mnd // checksum, size and path
			return nil, fmt.Errorf("%w: %s: %s entry %q", ErrMalformedMetadata, aptReleasePath, section, line)
		}
		href := fields[2]
		if !strings.HasPrefix(href, pkglistPrefix) || !strings.HasSuffix(href, pkglistSuffix) {
			continue
		}
		size, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || size <= 0 || !safeHref(href) {
			return nil, fmt.Errorf("%w: %s: %s entry %q", ErrMalformedMetadata, aptReleasePath, section, line)
		}
		checksum := strings.ToLower(fields[0])
		if have := listed[section][href]; have != nil {
			if have.checksum != checksum || have.size != size {
				return nil, fmt.Errorf("%w: %s lists %s twice in %s, with different checksums or sizes",
					ErrMalformedMetadata, aptReleasePath, href, section)
			}
			continue
		}
		file := &indexFile{
			href:     href,
			listedIn: aptReleasePath,
			checksum: checksum,
			size:     size,
			parse:    parsePkglist,
		}
		listed[section][href] = file
		if section == "MD5Sum" {
			file.checksumType, file.hash = "md5", md5.New() //nolint:gosec // as listed by the repository
			md5Files = append(md5Files, file)
			continue
		}
		hash, err := blake2b.New512(nil)
		if err != nil {
			return nil, err
		}
		file.checksumType, file.hash = "blake2b", hash
		blake2bFiles = append(blake2bFiles, file)
	}
	files := md5Files
	if hasBLAKE2b {
		files = blake2bFiles
		for _, file := range md5Files {
			if listed["BLAKE2b"][file.href] == nil {
				return nil, fmt.Errorf("%w: %s lists no BLAKE2b checksum of %s", ErrMalformedMetadata, aptReleasePath, file.href)
			}
		}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("%w: %s lists no %s<component>%s", ErrMalformedMetadata, aptReleasePath, pkglistPrefix, pkglistSuffix)
	}
	return files, nil
}

// parsePkglist reads the headers of a pkglist as a stream, calling fn for
// each package.
func parsePkglist(r io.Reader, fn func(record)) error {
	br := bufio.NewReader(r)
	for {
		raw, err := readHeader(br)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%w: pkglist: %w", ErrMalformedMetadata, err)
		}
		h, err := raw.decode()
		if err != nil {
			return fmt.Errorf("%w: pkglist: %w", ErrMalformedMetadata, err)
		}
		rec := h.record()
		if rec.name == "" || h.text(tagVersion) == "" {
			return fmt.Errorf("%w: pkglist: package without a name or version", ErrMalformedMetadata)
		}
		fn(rec)
	}
}

// rawHeader is an rpm header as it is stored: an index of tags and the data
// they point into.
type rawHeader struct {
	index []byte
	store []byte
}

// readHeaderIntro reads the start of a header and returns the sizes of the
// index and the store that follow it. It returns io.EOF when r ends before it.
func readHeaderIntro(r io.Reader) (indexSize, storeSize int, err error) {
	var intro [headerIntroSize]byte
	if _, err := io.ReadFull(r, intro[:]); err != nil {
		return 0, 0, err
	}
	if !bytes.HasPrefix(intro[:], headerMagic) {
		return 0, 0, errors.New("no rpm header")
	}
	count := binary.BigEndian.Uint32(intro[8:])
	size := binary.BigEndian.Uint32(intro[12:])
	if count > maxHeaderEntries || size > maxHeaderStore {
		return 0, 0, fmt.Errorf("rpm header of %d entries and %d bytes", count, size)
	}
	return int(count) * headerEntrySize, int(size), nil
}

// readHeader reads one header. It returns io.EOF when r ends before it.
func readHeader(r io.Reader) (*rawHeader, error) {
	indexSize, storeSize, err := readHeaderIntro(r)
	if err != nil {
		return nil, err
	}

	// Copied rather than read into a slice of the size the header claims, so
	// a short file doesn't make it allocate that much.
	var data bytes.Buffer
	if _, err := io.CopyN(&data, r, int64(indexSize+storeSize)); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}

	return &rawHeader{index: data.Bytes()[:indexSize], store: data.Bytes()[indexSize:]}, nil
}

// header holds the values of the tags read here.
type header struct {
	texts map[uint32][]string
	ints  map[uint32][]uint32
}

// decode reads the values of the tags used here. A tag that is missing has
// none; one whose values can't be read is an error, so it isn't taken for a
// missing one. Values don't overlap, so together they are no larger than the
// store: many entries that point at the same bytes are refused.
func (raw *rawHeader) decode() (*header, error) {
	h := &header{texts: map[uint32][]string{}, ints: map[uint32][]uint32{}}
	left := int64(len(raw.store))
	for index := raw.index; len(index) > 0; index = index[headerEntrySize:] {
		tag := binary.BigEndian.Uint32(index)
		kind := binary.BigEndian.Uint32(index[4:])
		offset := int64(binary.BigEndian.Uint32(index[8:]))
		count := int64(binary.BigEndian.Uint32(index[12:]))
		ok := offset <= int64(len(raw.store)) && count <= maxHeaderValues
		var data, rest []byte
		if ok {
			data = raw.store[offset:min(offset+left, int64(len(raw.store)))]
		}
		switch tag {
		case tagName, tagVersion, tagRelease, tagSummary, tagLicense, tagPackager, tagURL, tagArch, tagSourceRPM,
			tagRequireName, tagRequireVersion, tagAptFileName, tagAptMD5, tagAptBLAKE2b, tagAptDirectory:
			if ok {
				h.texts[tag], rest, ok = decodeTexts(data, kind, int(count))
			}
		case tagEpoch, tagBuildTime, tagSize, tagRequireFlags, tagAptFileSize:
			if ok {
				h.ints[tag], rest, ok = decodeInts(data, kind, int(count))
			}
		default:
			continue
		}
		if !ok {
			return nil, fmt.Errorf("rpm header tag %d can't be read", tag)
		}
		left -= int64(len(data) - len(rest))
	}
	return h, nil
}

// decodeTexts reads strings and returns what follows them. Old packages have
// text that isn't UTF-8, whose bytes are replaced.
func decodeTexts(store []byte, kind uint32, count int) (values []string, rest []byte, ok bool) {
	if kind != typeString && kind != typeStringArray && kind != typeI18NString {
		return nil, nil, false
	}
	for range count {
		value, after, found := bytes.Cut(store, []byte{0})
		if !found {
			return nil, nil, false
		}
		values = append(values, strings.ToValidUTF8(string(value), "\uFFFD"))
		store = after
	}
	return values, store, true
}

// decodeInts reads numbers and returns what follows them.
func decodeInts(store []byte, kind uint32, count int) (values []uint32, rest []byte, ok bool) {
	const size = 4
	if kind != typeInt32 || count*size > len(store) {
		return nil, nil, false
	}
	values = make([]uint32, count)
	for i := range values {
		values[i] = binary.BigEndian.Uint32(store[i*size:])
	}
	return values, store[count*size:], true
}

// text returns the string of a tag: of a translated one, the untranslated
// text, which comes first.
func (h *header) text(tag uint32) string {
	if values := h.texts[tag]; len(values) > 0 {
		return values[0]
	}
	return ""
}

func (h *header) int(tag uint32) int64 {
	if values := h.ints[tag]; len(values) > 0 {
		return int64(values[0])
	}
	return 0
}

func (h *header) record() record {
	rec := record{
		name:          h.text(tagName),
		arch:          h.text(tagArch),
		epoch:         strconv.FormatInt(h.int(tagEpoch), 10),
		version:       evr("", h.text(tagVersion), h.text(tagRelease)),
		summary:       h.text(tagSummary),
		packager:      h.text(tagPackager),
		url:           h.text(tagURL),
		license:       h.text(tagLicense),
		sourceRPM:     h.text(tagSourceRPM),
		size:          h.int(tagAptFileSize),
		installedSize: h.int(tagSize),
		requires:      h.requires(),
	}
	if build := h.int(tagBuildTime); build > 0 {
		rec.buildTime = time.Unix(build, 0).UTC()
	}
	if sum := h.text(tagAptBLAKE2b); sum != "" {
		rec.checksumType, rec.checksum = "blake2b", strings.ToLower(sum)
	} else if sum := h.text(tagAptMD5); sum != "" {
		rec.checksumType, rec.checksum = "md5", strings.ToLower(sum)
	}
	if href := h.text(tagAptDirectory) + "/" + h.text(tagAptFileName); safeHref(href) {
		rec.href = href
	}
	rec.partial = rec.href != "" && rec.license == "" && rec.url == ""
	return rec
}

func (h *header) requires() []core.Dependency {
	names, versions, flags := h.texts[tagRequireName], h.texts[tagRequireVersion], h.ints[tagRequireFlags]
	entries := make([]core.Dependency, 0, len(names))
	for i, name := range names {
		dep := core.Dependency{Name: name, Scope: core.Runtime}
		if i < len(versions) && i < len(flags) {
			dep.Requirements = aptRequirement(flags[i], versions[i])
		}
		entries = append(entries, dep)
	}
	return packageRequirements(entries)
}

// aptRequirement renders a constraint whose version is one string,
// [epoch:]version-release[:disttag]. The disttag names the build of a
// release and is no part of a package's version here, so it is left out.
func aptRequirement(flags uint32, version string) string {
	op := ""
	if flags&senseLess != 0 {
		op += "<"
	}
	if flags&senseGreater != 0 {
		op += ">"
	}
	if flags&senseEqual != 0 {
		op += "="
	}
	if op == "" || version == "" {
		return ""
	}
	if dash := strings.Index(version, "-"); dash >= 0 {
		release, _, _ := strings.Cut(version[dash:], ":")
		version = version[:dash] + release
	}
	return op + " " + strings.TrimPrefix(version, "0:")
}

// fileFields are the fields a pkglist leaves out.
type fileFields struct {
	license string
	url     string
}

// complete fills in the license and URL of a partial record from the header
// at the start of the package file, the only place that has them. The rest of
// the file is not downloaded. A failure is returned, so that a package isn't
// taken for one without a license.
func (r *Registry) complete(ctx context.Context, rec record) (record, error) {
	if !rec.partial {
		return rec, nil
	}
	r.mu.Lock()
	fields, ok := r.fileFields[rec.href]
	r.mu.Unlock()
	if !ok {
		fileURL := r.repoURL + "/" + rec.href
		err := r.client.Stream(ctx, fileURL, func(body io.Reader) error {
			h, err := readFileHeader(body)
			if err != nil {
				return fmt.Errorf("%w: %s: %w", ErrMalformedMetadata, fileURL, err)
			}
			if got := h.record(); got.name != rec.name || got.evr() != rec.evr() {
				return fmt.Errorf("%w: %s holds %s %s", ErrMalformedMetadata, fileURL, got.name, got.evr())
			}
			fields = fileFields{license: h.text(tagLicense), url: h.text(tagURL)}
			return nil
		})
		if err != nil {
			return record{}, err
		}
		r.mu.Lock()
		if r.fileFields == nil {
			r.fileFields = map[string]fileFields{}
		}
		r.fileFields[rec.href] = fields
		r.mu.Unlock()
	}
	rec.license, rec.url = fields.license, fields.url
	return rec, nil
}

// readFileHeader reads the header of a package file, which follows a lead
// and a signature header padded to 8 bytes. Those two are skipped.
func readFileHeader(r io.Reader) (*header, error) {
	br := bufio.NewReader(r)
	lead := make([]byte, rpmLeadSize)
	if _, err := io.ReadFull(br, lead); err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(lead, leadMagic) {
		return nil, errors.New("not an rpm package")
	}
	indexSize, storeSize, err := readHeaderIntro(br)
	if err != nil {
		return nil, fmt.Errorf("signature: %w", err)
	}
	padding := (signatureAlign - storeSize%signatureAlign) % signatureAlign
	if _, err := br.Discard(indexSize + storeSize + padding); err != nil {
		return nil, fmt.Errorf("signature: %w", err)
	}
	raw, err := readHeader(br)
	if err != nil {
		return nil, err
	}
	return raw.decode()
}
