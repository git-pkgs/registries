package luarocks

import (
	"slices"
	"strconv"
	"strings"
)

// Versions are ranked as luarocks/core/vers.lua does. A rock version is a
// version such as 3.0rc1 followed by a revision, as in 3.0rc1-2. Numbers and
// words in the version are components that are compared one by one. A modifier
// such as rc or beta is below zero, so 3.0rc1 is below 3.0, and dev, scm and
// cvs are far above any number. The revision only breaks a tie between two
// versions that both have one.
var versionDeltas = map[string]float64{
	"dev":   120000000,
	"scm":   110000000,
	"cvs":   100000000,
	"rc":    -1000,
	"pre":   -10000,
	"beta":  -100000,
	"alpha": -1000000,
}

// developmentThreshold is the lowest value of a dev, scm or cvs component.
const developmentThreshold = 100000000

// wordNumberScale is how much a number after a word adds to its component.
const wordNumberScale = 100000

// parsedVersion is a version split into components, and its revision.
type parsedVersion struct {
	components  []float64
	revision    int
	hasRevision bool
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func skipSeparators(s string) string {
	return strings.TrimLeft(s, ".-_")
}

// parseVersion splits a version the way parse_version does in vers.lua.
func parseVersion(version string) parsedVersion {
	var p parsedVersion
	v := strings.TrimSpace(version)

	// A revision is a last "-" followed by digits only.
	if i := strings.LastIndex(v, "-"); i >= 0 && i < len(v)-1 {
		digits := v[i+1:]
		if n, err := strconv.Atoi(digits); err == nil && !strings.ContainsFunc(digits, func(r rune) bool { return r < '0' || r > '9' }) {
			p.revision, p.hasRevision = n, true
			v = v[:i]
		}
	}

	// A number adds to the component at the index and moves on. A word sets
	// the component at the index and stays, so a number after it adds to it.
	index := 0
	set := func(value float64) {
		if index < len(p.components) {
			p.components[index] = value
		} else {
			p.components = append(p.components, value)
		}
	}
	for len(v) > 0 {
		switch c := v[0]; {
		case isDigit(c):
			j := 1
			for j < len(v) && isDigit(v[j]) {
				j++
			}
			n, _ := strconv.ParseFloat(v[:j], 64)
			if index < len(p.components) {
				p.components[index] += n / wordNumberScale
			} else {
				p.components = append(p.components, n)
			}
			index++
			v = skipSeparators(v[j:])
		case isLetter(c):
			j := 1
			for j < len(v) && isLetter(v[j]) {
				j++
			}
			word := v[:j]
			value, known := versionDeltas[word]
			if !known {
				value = float64(word[0]) / 1000
			}
			set(value)
			v = skipSeparators(v[j:])
		default:
			// A version that cannot be read. vers.lua warns and stops here.
			set(0)
			return p
		}
	}
	return p
}

// isDevVersion reports whether a version has a dev, scm or cvs component.
func isDevVersion(version string) bool {
	return slices.ContainsFunc(parseVersion(version).components, func(c float64) bool {
		return c >= developmentThreshold
	})
}

// compareVersions returns a positive number when a is newer than b, a negative
// number when it is older and zero when they are the same.
func compareVersions(a, b string) int {
	pa, pb := parseVersion(a), parseVersion(b)
	for i := 0; i < len(pa.components) || i < len(pb.components); i++ {
		var x, y float64
		if i < len(pa.components) {
			x = pa.components[i]
		}
		if i < len(pb.components) {
			y = pb.components[i]
		}
		if x != y {
			if x > y {
				return 1
			}
			return -1
		}
	}
	if pa.hasRevision && pb.hasRevision && pa.revision != pb.revision {
		if pa.revision > pb.revision {
			return 1
		}
		return -1
	}
	return 0
}
