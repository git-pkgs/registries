package apk

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// defaultSpec is where packages are when the index does not say.
const defaultSpec = "${name}-${version}.apk"

// unsafePathChars would change the meaning of a URL path.
const unsafePathChars = `\?#%`

// location says where an index's packages are. The path is an expanded
// pkgname-spec, which is relative to base unless it is an absolute URL.
type location struct {
	base string // empty for an absolute spec
	spec string
}

// newLocation resolves an index's pkgname-spec. As in apk-tools, it is relative
// to the repository, the parent of the architecture directory, or to the index
// file's directory if the index was given by its own URL.
//
// Alpine's spec starts with the architecture, so it only fits the first case.
// It is recognised for an exact index URL too, since an exact URL can name the
// index in an architecture directory.
func newLocation(spec, dirURL string, exact bool, records []record) (location, error) {
	loc := location{base: dirURL, spec: spec}
	if strings.Contains(spec, "://") {
		loc.base = ""
	} else if parent, dir, ok := splitDir(dirURL); ok && (!exact || startsWithArch(spec, dir, records)) {
		loc.base = parent
	}
	example := record{name: "name", version: "1", arch: "arch", sum: checksum{Hex: "00"}}
	if _, ok := loc.url(example); !ok {
		return location{}, fmt.Errorf("%w: unusable pkgname-spec %q", ErrMalformedIndex, spec)
	}
	return loc, nil
}

func startsWithArch(spec, dir string, records []record) bool {
	first, _, nested := strings.Cut(spec, "/")
	if !nested {
		return false
	}
	if first != "${arch}" {
		return first == dir
	}
	for _, rec := range records {
		if rec.arch == dir {
			return true
		}
	}
	return false
}

// splitDir splits off the last path segment of a URL, if it has one.
func splitDir(rawURL string) (parent, dir string, ok bool) {
	u, err := url.Parse(rawURL)
	if err != nil || strings.Trim(u.Path, "/") == "" {
		return "", "", false
	}
	i := strings.LastIndex(rawURL, "/")
	return rawURL[:i], rawURL[i+1:], true
}

// url returns the package's URL, or false if its values would make the URL
// point anywhere the spec does not.
func (l location) url(rec record) (string, bool) {
	expanded, ok := expandSpec(l.spec, rec)
	if !ok || strings.ContainsAny(expanded, unsafePathChars) {
		return "", false
	}
	path, full := expanded, l.base+"/"+expanded
	if l.base == "" {
		u, err := url.Parse(expanded)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return "", false
		}
		path, full = strings.TrimPrefix(u.Path, "/"), expanded
	}
	for element := range strings.SplitSeq(path, "/") {
		if element == "" || element == "." || element == ".." {
			return "", false
		}
	}
	return full, true
}

// expandSpec replaces ${name}, ${version}, ${arch} and ${hash}. A length, as
// in ${hash:8}, truncates the value.
func expandSpec(spec string, rec record) (string, bool) {
	var out strings.Builder
	for {
		literal, rest, found := strings.Cut(spec, "${")
		out.WriteString(literal)
		if !found {
			return out.String(), true
		}
		var key string
		if key, spec, found = strings.Cut(rest, "}"); !found {
			return "", false
		}
		key, length, truncated := strings.Cut(key, ":")
		var value string
		switch key {
		case "name":
			value = rec.name
		case "version":
			value = rec.version
		case archKey:
			value = rec.arch
		case "hash":
			value = rec.sum.Hex
		}
		if value == "" || strings.Contains(value, "/") {
			return "", false
		}
		if truncated {
			n, err := strconv.ParseUint(length, 10, 31)
			if err != nil {
				return "", false
			}
			value = value[:min(int(n), len(value))]
		}
		out.WriteString(value)
	}
}
