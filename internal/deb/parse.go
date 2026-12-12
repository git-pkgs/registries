package deb

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/git-pkgs/registries/repoindex"
)

// maxLineSize bounds one index line. bookworm main has a 75,649-byte
// Provides: line.
const maxLineSize = 1 << 20

// record is one stanza of a Packages index, with the fields the client uses.
type record struct {
	name          string
	version       string
	arch          string
	source        string
	maintainer    string
	description   string
	homepage      string
	section       string
	filename      string
	sha256        string
	size          int64
	installedSize int64
	depends       string
	preDepends    string

	// Where the stanza was read.
	suite     string
	component string
	distro    string
}

// parseStanzas reads a Packages index as a stream, calling fn for each
// stanza. Field names are matched case-insensitively and folded lines are
// joined, as deb822(5) asks of readers.
func parseStanzas(r io.Reader, fn func(record)) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(nil, maxLineSize)
	var rec record
	var field string // the field a continuation line belongs to
	inStanza := false
	lineNo := 0

	finish := func() error {
		if !inStanza {
			return nil
		}
		if rec.name == "" || rec.version == "" {
			return fmt.Errorf("%w: stanza ending at line %d has no Package or Version", ErrMalformedIndex, lineNo)
		}
		fn(rec)
		rec, field, inStanza = record{}, "", false
		return nil
	}

	for scanner.Scan() {
		lineNo++
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			if err := finish(); err != nil {
				return err
			}
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if !inStanza {
				return fmt.Errorf("%w: line %d continues no field", ErrMalformedIndex, lineNo)
			}
			rec.continueField(field, strings.TrimSpace(line))
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			return fmt.Errorf("%w: line %d is not a field", ErrMalformedIndex, lineNo)
		}
		inStanza = true
		field = strings.ToLower(key)
		if err := rec.set(field, strings.TrimSpace(value)); err != nil {
			return fmt.Errorf("%w: line %d: %w", ErrMalformedIndex, lineNo, err)
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("%w: %w", ErrMalformedIndex, err)
	}
	return finish()
}

func (rec *record) set(field, value string) error {
	var err error
	switch field {
	case "package":
		rec.name = value
	case "version":
		rec.version = value
	case "architecture":
		rec.arch = value
	case "source":
		rec.source = value
	case "maintainer":
		rec.maintainer = value
	case "description":
		rec.description = value
	case "homepage":
		rec.homepage = value
	case "section":
		rec.section = value
	case "filename":
		rec.filename = value
	case "sha256":
		rec.sha256 = value
	case "size":
		rec.size, err = strconv.ParseInt(value, 10, 64)
	case "installed-size":
		rec.installedSize, err = strconv.ParseInt(value, 10, 64)
	case "depends":
		rec.depends = value
	case "pre-depends":
		rec.preDepends = value
	}
	return err
}

// continueField appends a folded line to the relationship fields. Other
// multi-line fields, such as Description, keep their first line.
func (rec *record) continueField(field, value string) {
	switch field {
	case "depends":
		rec.depends = joinFolded(rec.depends, value)
	case "pre-depends":
		rec.preDepends = joinFolded(rec.preDepends, value)
	}
}

func joinFolded(s, more string) string {
	if s == "" {
		return more
	}
	return s + " " + more
}

// fileSum is a Release file's SHA256 entry for one index file.
type fileSum struct {
	sha256 string
	size   int64
}

// release is the part of a Release or InRelease file the client uses.
type release struct {
	codename string
	suite    string
	// validUntil is the Valid-Until field as written, checked only for a
	// signed Release.
	validUntil string
	// files maps a path under dists/<suite>/ to its SHA256 entry.
	files map[string]fileSum
}

// parseRelease reads a Release file, or an InRelease file, whose
// clearsigned text is read without checking the signature.
func parseRelease(data []byte) (*release, error) {
	doc, err := repoindex.ParseDebianRelease(data)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrMalformedIndex, err)
	}
	rel := &release{
		codename:   doc.Codename,
		suite:      doc.Suite,
		validUntil: doc.ValidUntil,
		files:      make(map[string]fileSum, len(doc.SHA256)),
	}
	for _, f := range doc.SHA256 {
		rel.files[f.Path] = fileSum{sha256: f.SHA256, size: f.Size}
	}
	return rel, nil
}

// distro is the codename a suite's packages are recorded under:
// bookworm-updates and bookworm-security are bookworm.
func distro(codename string) string {
	name, _, _ := strings.Cut(codename, "-")
	return name
}

// dependency is one relationship from Depends or Pre-Depends.
type dependency struct {
	name        string
	requirement string
}

// parseDependencies reads relationship fields. Of alternatives ("a | b")
// the first is kept, as apt tries it first; architecture qualifiers
// (zlib1g:any), architecture restrictions ([linux-any]) and build profiles
// (<!nocheck>) are dropped.
func parseDependencies(fields ...string) []dependency {
	var deps []dependency
	for _, field := range fields {
		for _, group := range strings.Split(field, ",") {
			first, _, _ := strings.Cut(group, "|")
			// The version comes first: its << and >> are not profiles.
			name, rest, versioned := strings.Cut(first, "(")
			requirement := ""
			if versioned {
				requirement, _, _ = strings.Cut(rest, ")")
			}
			// What is left of the name ends at a qualifier, restriction or
			// profile.
			if i := strings.IndexAny(name, ":[<"); i >= 0 {
				name = name[:i]
			}
			if name = strings.TrimSpace(name); name == "" {
				continue
			}
			deps = append(deps, dependency{name: name, requirement: strings.TrimSpace(requirement)})
		}
	}
	return deps
}

// safePoolPath reports whether a Filename stays under the archive root:
// relative, without dot segments, escapes or URL syntax.
func safePoolPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.ContainsAny(p, `\?#%:`) {
		return false
	}
	for _, segment := range strings.Split(p, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	return true
}
