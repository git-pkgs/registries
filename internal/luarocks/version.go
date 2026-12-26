package luarocks

import (
	"strconv"
	"strings"
)

// Version ranking follows LuaRocks: a rock version is a version such as 3.0rc1
// followed by a revision, as in 3.0rc1-2. Letters after a number lower it for
// a pre-release and raise it for a development version.
var versionDeltas = map[string]int{
	"dev":   120000000,
	"scm":   1000,
	"cvs":   1000,
	"rc":    -1000,
	"pre":   -10000,
	"beta":  -100000,
	"alpha": -1000000,
}

func isDevVersion(version string) bool {
	main, _ := splitRevision(version)
	for _, dev := range []string{"scm", "cvs", "dev"} {
		if strings.HasPrefix(main, dev) {
			return true
		}
	}
	return false
}

func splitRevision(version string) (main, revision string) {
	if i := strings.LastIndex(version, "-"); i >= 0 {
		return version[:i], version[i+1:]
	}
	return version, ""
}

// versionKey turns a version into numbers that compare element by element.
func versionKey(version string) []int {
	main, revision := splitRevision(version)
	var key []int
	for i := 0; i < len(main); {
		switch c := main[i]; {
		case c >= '0' && c <= '9':
			j := i
			for j < len(main) && main[j] >= '0' && main[j] <= '9' {
				j++
			}
			n, _ := strconv.Atoi(main[i:j])
			key = append(key, n)
			i = j
		case c >= 'a' && c <= 'z':
			j := i
			for j < len(main) && main[j] >= 'a' && main[j] <= 'z' {
				j++
			}
			delta := versionDeltas[main[i:j]]
			if len(key) == 0 || delta > 1000000 {
				key = append(key, delta)
			} else {
				key[len(key)-1] += delta
			}
			i = j
		default:
			i++
		}
	}
	rev, _ := strconv.Atoi(revision)
	return append(key, rev)
}

// compareVersions returns a positive number when a is newer than b, a negative
// number when it is older and zero when they are the same.
func compareVersions(a, b string) int {
	ka, kb := versionKey(a), versionKey(b)
	for i := 0; i < len(ka) || i < len(kb); i++ {
		var x, y int
		if i < len(ka) {
			x = ka[i]
		}
		if i < len(kb) {
			y = kb[i]
		}
		if x != y {
			if x > y {
				return 1
			}
			return -1
		}
	}
	return 0
}
