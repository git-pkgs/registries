package nimble

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func pkt(payload string) string {
	return fmt.Sprintf("%04x%s", len(payload)+4, payload)
}

func TestParseTags(t *testing.T) {
	sha := strings.Repeat("a", 40)
	advertisement := pkt("# service=git-upload-pack\n") + "0000" +
		pkt(sha+" HEAD\x00multi_ack side-band symref=HEAD:refs/heads/main\n") +
		pkt(sha+" refs/heads/main\n") +
		pkt(sha+" refs/pull/1/head\n") +
		pkt(sha+" refs/tags/v1.0.0\n") +
		pkt(sha+" refs/tags/v1.0.0^{}\n") +
		pkt(sha+" refs/tags/nightly\n") +
		pkt(sha+" refs/tags/1.2.3-rc1\n") +
		"0000"
	got, err := parseTags([]byte(advertisement))
	if err != nil {
		t.Fatalf("parseTags failed: %v", err)
	}
	if want := []string{"v1.0.0", "nightly", "1.2.3-rc1"}; !slices.Equal(got, want) {
		t.Errorf("parseTags = %v, want %v", got, want)
	}

	// The capabilities follow a NUL on the first ref, which is a tag when the
	// server does not advertise HEAD.
	got, err = parseTags([]byte(pkt("# service=git-upload-pack\n") + "0000" + pkt(sha+" refs/tags/v2.0.0\x00multi_ack side-band\n") + pkt(sha+" refs/tags/v2.1.0\n") + "0000"))
	if err != nil || !slices.Equal(got, []string{"v2.0.0", "v2.1.0"}) {
		t.Errorf("parseTags(first ref is a tag) = %v, %v", got, err)
	}

	// A repository without tags is a valid advertisement.
	got, err = parseTags([]byte(pkt("# service=git-upload-pack\n") + "0000" + pkt(sha+" HEAD\x00caps\n") + "0000"))
	if err != nil || len(got) != 0 {
		t.Errorf("parseTags(no tags) = %v, %v", got, err)
	}
}

func TestParseTagsRejectsOtherInput(t *testing.T) {
	sha := strings.Repeat("a", 40)
	tests := map[string]string{
		"empty":                "",
		"html":                 "<html>Bad gateway</html>",
		"no service line":      pkt(sha+" refs/tags/v1.0.0\n") + "0000",
		"short header":         pkt("# service=git-upload-pack\n") + "00",
		"length past the end":  pkt("# service=git-upload-pack\n") + "ffff" + sha,
		"length below header":  pkt("# service=git-upload-pack\n") + "0002",
		"length is not number": pkt("# service=git-upload-pack\n") + "zzzz",
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			if tags, err := parseTags([]byte(body)); err == nil {
				t.Errorf("parseTags = %v, want an error", tags)
			}
		})
	}
}

func TestReleaseVersion(t *testing.T) {
	// The cases follow isReleaseVersionTag in nimble's download.nim.
	tests := map[string]struct {
		version string
		ok      bool
	}{
		"1.2.3":                {"1.2.3", true},
		"v1.2.3":               {"1.2.3", true},
		"V1.2":                 {"1.2", true},
		"1.0":                  {"1.0", true},
		"v1.2.3-rc1":           {"1.2.3-rc1", true},
		"release-1.2.3":        {"1.2.3", true},
		"v2":                   {"2", true},
		"V10":                  {"10", true},
		"2024":                 {"", false},
		"nightly":              {"", false},
		"altona_v1":            {"", false},
		"201903-testnet0":      {"", false},
		"altair-beta":          {"", false},
		"v":                    {"", false},
		"v1a":                  {"", false},
		"1.":                   {"", false},
		"1.x":                  {"", false},
		"--output=/x/1.0":      {"", false},
		"-1.0":                 {"", false},
		"":                     {"", false},
		"release/1.2.0":        {"1.2.0", true},
		"1.2.3^{}":             {"1.2.3^{}", true},
		"pre-release-v1.0.0-a": {"1.0.0-a", true},
	}
	for tag, want := range tests {
		got, ok := releaseVersion(tag)
		if got != want.version || ok != want.ok {
			t.Errorf("releaseVersion(%q) = %q, %v, want %q, %v", tag, got, ok, want.version, want.ok)
		}
	}
}
