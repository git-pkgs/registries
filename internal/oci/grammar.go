package oci

// The name, tag and digest grammars are matched by hand rather than with
// package-level regular expressions. Under TinyGo's WebAssembly targets
// compiling them panics at init ("regexp: unhandled case in compile"). This
// package is linked into every build that imports the module root.

const (
	maxTagLength  = 128
	sha256HexSize = 64
	sha512HexSize = 128
)

func isLowerAlnum(c byte) bool { return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' }

func isAlnum(c byte) bool { return isLowerAlnum(c) || c >= 'A' && c <= 'Z' }

func isLowerHex(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' }

// isTag matches the distribution spec's tag grammar,
// [a-zA-Z0-9_][a-zA-Z0-9._-]{0,127}.
func isTag(s string) bool {
	if s == "" || len(s) > maxTagLength || !(isAlnum(s[0]) || s[0] == '_') {
		return false
	}
	for i := 1; i < len(s); i++ {
		if c := s[i]; !isAlnum(c) && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// isVerifiableDigest matches the digests the client can check:
// sha256:[a-f0-9]{64} or sha512:[a-f0-9]{128}.
func isVerifiableDigest(s string) bool {
	var hex string
	switch {
	case len(s) > len("sha256:") && s[:len("sha256:")] == "sha256:":
		hex = s[len("sha256:"):]
		if len(hex) != sha256HexSize {
			return false
		}
	case len(s) > len("sha512:") && s[:len("sha512:")] == "sha512:":
		hex = s[len("sha512:"):]
		if len(hex) != sha512HexSize {
			return false
		}
	default:
		return false
	}
	for i := 0; i < len(hex); i++ {
		if !isLowerHex(hex[i]) {
			return false
		}
	}
	return true
}

// isDescriptorDigest matches the image spec's digest grammar,
// [a-z0-9]+([+._-][a-z0-9]+)*:[a-zA-Z0-9=_-]+, which allows algorithms
// the client does not verify.
func isDescriptorDigest(s string) bool {
	colon := -1
	for i := 0; i < len(s); i++ {
		if s[i] == ':' {
			colon = i
			break
		}
	}
	if colon < 0 || !separated(s[:colon], func(sep string) bool {
		return len(sep) == 1 && (sep[0] == '+' || sep[0] == '.' || sep[0] == '_' || sep[0] == '-')
	}) {
		return false
	}
	encoded := s[colon+1:]
	if encoded == "" {
		return false
	}
	for i := 0; i < len(encoded); i++ {
		if c := encoded[i]; !isAlnum(c) && c != '=' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// isRepository matches the distribution spec's repository name grammar:
// components of [a-z0-9]+ joined by ".", "_", "__" or one or more "-",
// separated by "/".
func isRepository(s string) bool {
	start := 0
	for i := 0; i <= len(s); i++ {
		if i < len(s) && s[i] != '/' {
			continue
		}
		if !separated(s[start:i], isNameSeparator) {
			return false
		}
		start = i + 1
	}
	return true
}

func isNameSeparator(sep string) bool {
	switch sep {
	case ".", "_", "__":
		return true
	}
	for i := 0; i < len(sep); i++ {
		if sep[i] != '-' {
			return false
		}
	}
	return sep != ""
}

// separated reports whether s is runs of [a-z0-9] joined by separators
// that ok accepts, starting and ending with a run.
func separated(s string, ok func(string) bool) bool {
	if s == "" || !isLowerAlnum(s[0]) || !isLowerAlnum(s[len(s)-1]) {
		return false
	}
	for i := 0; i < len(s); {
		if isLowerAlnum(s[i]) {
			i++
			continue
		}
		j := i
		for j < len(s) && !isLowerAlnum(s[j]) {
			j++
		}
		if !ok(s[i:j]) {
			return false
		}
		i = j
	}
	return true
}
