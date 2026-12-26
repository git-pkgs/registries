package nimble

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// A git server advertises its refs at info/refs?service=git-upload-pack as
// pkt-lines: four hex digits with the length of the line including those four,
// then the payload, and 0000 as a flush packet. The first line names the
// service, and each ref line is "<sha> <ref>", with the capabilities after a
// NUL on the first one.

const (
	pktHeaderLength = 4
	tagPrefix       = "refs/tags/"
	peeledSuffix    = "^{}"
)

// parseTags returns the tag names in a ref advertisement, in the order they
// are listed. The line that peels an annotated tag to its commit is left out.
func parseTags(data []byte) ([]string, error) {
	var tags []string
	sawService := false
	for len(data) > 0 {
		if len(data) < pktHeaderLength {
			return nil, errors.New("truncated pkt-line header")
		}
		n, err := strconv.ParseUint(string(data[:pktHeaderLength]), 16, 16)
		if err != nil {
			return nil, fmt.Errorf("not a git ref advertisement: bad pkt-line length %q", data[:pktHeaderLength])
		}
		if n == 0 { // a flush packet
			data = data[pktHeaderLength:]
			continue
		}
		if n < pktHeaderLength || int(n) > len(data) {
			return nil, fmt.Errorf("pkt-line of %d bytes does not fit", n)
		}
		line := data[pktHeaderLength:n]
		data = data[n:]

		if bytes.HasPrefix(line, []byte("# service=")) {
			sawService = true
			continue
		}
		if !sawService {
			return nil, errors.New("not a git ref advertisement: no service line")
		}
		if i := bytes.IndexByte(line, 0); i >= 0 {
			line = line[:i]
		}
		_, ref, ok := strings.Cut(strings.TrimRight(string(line), "\n"), " ")
		if !ok || !strings.HasPrefix(ref, tagPrefix) || strings.HasSuffix(ref, peeledSuffix) {
			continue
		}
		tags = append(tags, strings.TrimPrefix(ref, tagPrefix))
	}
	if !sawService {
		return nil, errors.New("not a git ref advertisement: empty")
	}
	return tags, nil
}

// releaseVersion returns the version a tag stands for, or false when the tag is
// not a release. It follows isReleaseVersionTag in Nimble's download.nim: an
// optional prefix without digits, and then major.minor with anything after
// them, or a single number only when the prefix is exactly v or V.
func releaseVersion(tag string) (string, bool) {
	if strings.HasPrefix(tag, "-") {
		return "", false // git would read the tag as an option
	}
	i := strings.IndexAny(tag, "0123456789")
	if i < 0 {
		return "", false
	}
	version := tag[i:]

	major, rest := leadingDigits(version)
	if major != "" && strings.HasPrefix(rest, ".") {
		if minor, _ := leadingDigits(rest[1:]); minor != "" {
			return version, true
		}
	}

	// With no dot a single number is only a version when written v<digits>.
	prefix := tag[:i]
	if (prefix == "v" || prefix == "V") && rest == "" {
		return version, true
	}
	return "", false
}

func leadingDigits(s string) (digits, rest string) {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	return s[:i], s[i:]
}
