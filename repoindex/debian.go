package repoindex

import (
	"bufio"
	"bytes"
	"fmt"
	"strconv"
	"strings"
)

// maxReleaseLine bounds one Release line.
const maxReleaseLine = 1 << 20

// DebianRelease is the part of a Debian Release or InRelease file that
// describes the suite and its index files.
type DebianRelease struct {
	Suite    string
	Codename string
	// ValidUntil is the Valid-Until field as written.
	ValidUntil string
	// SHA256 lists the entries of the SHA256 section in file order, one per
	// path. Paths are relative to dists/<suite>/.
	SHA256 []DebianFile

	index map[string]int
}

// DebianFile is one entry of a Release file's SHA256 section.
type DebianFile struct {
	Path   string
	SHA256 string // lower case hex
	Size   int64
}

// File returns the SHA256 entry for path, relative to dists/<suite>/.
func (r *DebianRelease) File(path string) (DebianFile, bool) {
	if r.index != nil {
		if i, ok := r.index[path]; ok {
			return r.SHA256[i], true
		}
		return DebianFile{}, false
	}
	for _, f := range r.SHA256 {
		if f.Path == path {
			return f, true
		}
	}
	return DebianFile{}, false
}

// ParseDebianRelease reads a Release file, or an InRelease file whose
// clearsigned text is read without checking the signature. Field names are
// matched without regard to case. A path listed twice keeps its last entry.
func ParseDebianRelease(data []byte) (*DebianRelease, error) {
	text, err := clearsignedText(data)
	if err != nil {
		return nil, err
	}
	rel := &DebianRelease{index: map[string]int{}}
	scanner := bufio.NewScanner(bytes.NewReader(text))
	scanner.Buffer(nil, maxReleaseLine)
	field := ""
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if field != "sha256" {
				continue
			}
			file, err := parseSHA256Entry(line)
			if err != nil {
				return nil, err
			}
			if i, ok := rel.index[file.Path]; ok {
				rel.SHA256[i] = file
				continue
			}
			rel.index[file.Path] = len(rel.SHA256)
			rel.SHA256 = append(rel.SHA256, file)
			continue
		}
		key, value, _ := strings.Cut(line, ":")
		field = strings.ToLower(key)
		switch field {
		case "codename":
			rel.Codename = strings.TrimSpace(value)
		case "suite":
			rel.Suite = strings.TrimSpace(value)
		case "valid-until":
			rel.ValidUntil = strings.TrimSpace(value)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("%w: Release: %w", ErrMalformed, err)
	}
	return rel, nil
}

func parseSHA256Entry(line string) (DebianFile, error) {
	parts := strings.Fields(line)
	if len(parts) != 3 { //nolint:mnd // checksum, size, path
		return DebianFile{}, fmt.Errorf("%w: Release SHA256 entry %q", ErrMalformed, line)
	}
	size, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || size < 0 {
		return DebianFile{}, fmt.Errorf("%w: Release SHA256 entry %q", ErrMalformed, line)
	}
	return DebianFile{Path: parts[2], SHA256: strings.ToLower(parts[0]), Size: size}, nil
}

// clearsignedText returns the signed text of an OpenPGP clearsigned
// message, with dash escapes removed, or data unchanged if it is not one.
// A clearsigned message without its header separator or its signature is
// an error rather than an empty Release, which would check nothing.
func clearsignedText(data []byte) ([]byte, error) {
	const begin, sig = "-----BEGIN PGP SIGNED MESSAGE-----", "-----BEGIN PGP SIGNATURE-----"
	if !bytes.HasPrefix(data, []byte(begin)) {
		return data, nil
	}
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	// Armor headers such as Hash: end at the first blank line.
	_, body, ok := bytes.Cut(data, []byte("\n\n"))
	if !ok {
		return nil, fmt.Errorf("%w: clearsigned Release has no header separator", ErrMalformed)
	}
	end := bytes.Index(body, []byte("\n"+sig))
	if end < 0 {
		return nil, fmt.Errorf("%w: clearsigned Release has no signature", ErrMalformed)
	}
	lines := bytes.SplitAfter(body[:end+1], []byte("\n"))
	for i, line := range lines {
		lines[i] = bytes.TrimPrefix(line, []byte("- "))
	}
	return bytes.Join(lines, nil), nil
}
