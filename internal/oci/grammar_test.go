package oci

import (
	"math/rand/v2"
	"regexp"
	"strings"
	"testing"
)

// The hand-written matchers must agree with the grammars as regular
// expressions, which plain Go compiles.
func TestGrammarMatchesRegexp(t *testing.T) {
	for _, tt := range []struct {
		name    string
		pattern string
		match   func(string) bool
		chars   string
		cases   []string
	}{
		{"tag", `^[a-zA-Z0-9_][a-zA-Z0-9._-]{0,127}$`, isTag, "aZ9_.-/:",
			[]string{"", "_", ".a", "-a", "a", "v1.0.0", strings.Repeat("a", 128), strings.Repeat("a", 129), "a b", "é"}},
		{"verifiable digest", `^(sha256:[a-f0-9]{64}|sha512:[a-f0-9]{128})$`, isVerifiableDigest, "af09A:",
			[]string{"sha256:" + strings.Repeat("a", 64), "sha256:" + strings.Repeat("a", 63), "sha256:" + strings.Repeat("A", 64),
				"sha512:" + strings.Repeat("0", 128), "sha512:" + strings.Repeat("0", 64), "sha256:", "md5:abcd", "sha256" + strings.Repeat("a", 65)}},
		{"descriptor digest", `^[a-z0-9]+([+._-][a-z0-9]+)*:[a-zA-Z0-9=_-]+$`, isDescriptorDigest, "a9Z+._-:=/",
			[]string{"sha256:abc", "blake3:A=_-", "a+b.c_d-e:x", "a++b:x", "+a:x", "a+:x", "a:", ":x", "a:x:y", "a:x+y", "A:x"}},
		{"repository", `^[a-z0-9]+((\.|_|__|-+)[a-z0-9]+)*(/[a-z0-9]+((\.|_|__|-+)[a-z0-9]+)*)*$`, isRepository, "a9._-/A",
			[]string{"a", "a/b", "a__b", "a___b", "a---b", "a.-b", "a..b", "a/", "/a", "a//b", "library/alpine", "A/b", "a._b", "a_-b", "a-"}},
	} {
		re := regexp.MustCompile(tt.pattern)
		check := func(s string) {
			if got, want := tt.match(s), re.MatchString(s); got != want {
				t.Errorf("%s %q: matcher %v, regexp %v", tt.name, s, got, want)
			}
		}
		for _, s := range tt.cases {
			check(s)
		}
		rng := rand.New(rand.NewPCG(1, 2))
		for range 20000 {
			b := make([]byte, rng.IntN(12))
			for i := range b {
				b[i] = tt.chars[rng.IntN(len(tt.chars))]
			}
			check(string(b))
		}
	}
}
