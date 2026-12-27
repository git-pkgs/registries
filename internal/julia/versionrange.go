package julia

import (
	"fmt"
	"strconv"
	"strings"
)

const versionParts = 3 // major, minor and patch

// bound is a version bound as Pkg.jl has it, Pkg.Versions.VersionBound: up to
// three numbers, of which only the first n are given. "1" is bound{{1,0,0}, 1}
// and "*" is bound{{}, 0}, which allows everything.
type bound struct {
	t [versionParts]uint64
	n int
}

// parseBound reads "*", "1", "1.2" or "1.2.3", with an optional leading "v".
func parseBound(s string) (bound, error) {
	s = strings.TrimSpace(s)
	if s == "*" {
		return bound{}, nil
	}
	s = strings.TrimPrefix(s, "v")

	parts := strings.Split(s, ".")
	if len(parts) > versionParts {
		return bound{}, fmt.Errorf("invalid version bound %q", s)
	}

	b := bound{n: len(parts)}
	for i, p := range parts {
		n, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return bound{}, fmt.Errorf("invalid version bound %q", s)
		}
		b.t[i] = n
	}
	return b, nil
}

// versionRange is Pkg.Versions.VersionRange: the versions from the lower to the
// upper bound, both included. A bound with fewer than three numbers is a prefix,
// so "1.2" allows 1.2.0 and every later 1.2.x, and "1 - 1.5" is 1.0.0 up to 1.5.x.
type versionRange struct {
	lower, upper bound
}

// parseVersionRange reads a header of Deps.toml: "1", "0.21 - 1", "1.4 - 1.5",
// "0 - 0.20.0" or "*".
func parseVersionRange(s string) (versionRange, error) {
	parts := strings.Split(s, "-")
	if len(parts) > 2 { //nolint:mnd // a range is at most lower and upper
		return versionRange{}, fmt.Errorf("invalid version range %q", s)
	}

	lower, err := parseBound(parts[0])
	if err != nil {
		return versionRange{}, fmt.Errorf("invalid version range %q: %w", s, err)
	}
	upper := lower
	if len(parts) == 2 { //nolint:mnd
		if upper, err = parseBound(parts[1]); err != nil {
			return versionRange{}, fmt.Errorf("invalid version range %q: %w", s, err)
		}
	}

	// Pkg: lo.t == hi.t implies that digits past min(lo.n, hi.n) are zero
	if lower.t == upper.t {
		lower = upper
	}
	return versionRange{lower, upper}, nil
}

// contains is Base.in(v::VersionNumber, r::VersionRange). A bound only
// compares the numbers that it has.
func (r versionRange) contains(v [versionParts]uint64) bool {
	return compare(v, r.lower) >= 0 && compare(v, r.upper) <= 0
}

// compare orders v against the first b.n numbers of b.
func compare(v [versionParts]uint64, b bound) int {
	for i := 0; i < b.n; i++ {
		switch {
		case v[i] < b.t[i]:
			return -1
		case v[i] > b.t[i]:
			return 1
		}
	}
	return 0
}

// parseVersion reads the numbers of a version such as "1.14.0". A pre-release
// or build suffix is dropped, as Pkg ignores it when it matches a range, and a
// missing minor or patch number is zero.
func parseVersion(s string) ([versionParts]uint64, error) {
	var v [versionParts]uint64

	numbers := strings.TrimPrefix(strings.TrimSpace(s), "v")
	if i := strings.IndexAny(numbers, "-+"); i >= 0 {
		numbers = numbers[:i]
	}

	parts := strings.Split(numbers, ".")
	if len(parts) > versionParts {
		return v, fmt.Errorf("invalid version %q", s)
	}
	for i, p := range parts {
		n, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return v, fmt.Errorf("invalid version %q", s)
		}
		v[i] = n
	}
	return v, nil
}
