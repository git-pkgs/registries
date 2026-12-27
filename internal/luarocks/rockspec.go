package luarocks

import (
	"strings"
)

// rockspec holds the fields of a rockspec that the registry client reads.
type rockspec struct {
	Package      string
	Version      string
	Source       rockspecSource
	Description  rockspecDescription
	Dependencies []string
}

type rockspecSource struct {
	URL string
	Tag string
}

type rockspecDescription struct {
	Summary    string
	Detailed   string
	Homepage   string
	License    string
	Maintainer string
	Labels     []string
}

// parseRockspec reads the data fields of a rockspec without running it. A
// rockspec is a Lua script, so its top level can hold local functions and
// computed values. Only a top-level `name = value` whose value is a string,
// number, boolean or table of those is read, and anything else is skipped.
func parseRockspec(src string) *rockspec {
	l := &luaScanner{src: src}
	fields := make(map[string]any)

	braces, blocks := 0, 0
	prev := ""
	for {
		tok := l.next()
		before := prev
		prev = tok.text
		if tok.kind == tokString || tok.kind == tokNumber {
			prev = "" // the text of a string is not a keyword
		}
		switch {
		case tok.kind == tokEOF:
			return buildRockspec(fields)
		case tok.kind == tokSymbol && tok.text == "{":
			braces++
		case tok.kind == tokSymbol && tok.text == "}":
			braces--
		case tok.kind == tokIdent && isBlockOpener(tok.text):
			blocks++
		case tok.kind == tokIdent && (tok.text == "end" || tok.text == "until"):
			blocks--
		case tok.kind == tokIdent && braces == 0 && blocks == 0 && !notAField(before):
			name := tok.text
			save := l.pos
			if eq := l.next(); eq.kind != tokSymbol || eq.text != "=" {
				l.pos = save
				continue
			}
			valueStart := l.pos
			value, ok := l.parseValue()
			if l.failed {
				return buildRockspec(fields)
			}
			if ok && !l.continuesExpression() {
				fields[name] = value
				prev = ""
				continue
			}
			delete(fields, name) // a later assignment that is computed replaces it
			l.pos = valueStart
		}
	}
}

// notAField reports whether an identifier after this token is not a field of the rockspec.
func notAField(before string) bool {
	switch before {
	case "local", "for", ".", ":":
		return true
	}
	return false
}

// isBlockOpener reports whether a keyword opens a block that a later end closes.
// A for or while loop is closed by the end after its do, so only do counts.
func isBlockOpener(word string) bool {
	switch word {
	case "function", "if", "do", "repeat":
		return true
	}
	return false
}

func buildRockspec(fields map[string]any) *rockspec {
	r := &rockspec{}
	r.Package, _ = fields["package"].(string)
	r.Version, _ = fields["version"].(string)
	if src, ok := fields["source"].(*luaTable); ok {
		r.Source.URL = src.str("url")
		r.Source.Tag = src.str("tag")
	}
	if desc, ok := fields["description"].(*luaTable); ok {
		r.Description = rockspecDescription{
			Summary:    desc.str("summary"),
			Detailed:   desc.str("detailed"),
			Homepage:   desc.str("homepage"),
			License:    desc.str("license"),
			Maintainer: desc.str("maintainer"),
		}
		if labels, ok := desc.fields["labels"].(*luaTable); ok {
			for _, item := range labels.list {
				if s, ok := item.(string); ok {
					r.Description.Labels = append(r.Description.Labels, s)
				}
			}
		}
	}
	if deps, ok := fields["dependencies"].(*luaTable); ok {
		for _, item := range deps.list {
			if s, ok := item.(string); ok {
				r.Dependencies = append(r.Dependencies, s)
			}
		}
	}
	return r
}

type luaTable struct {
	list   []any
	fields map[string]any
}

func (t *luaTable) str(key string) string {
	s, _ := t.fields[key].(string)
	return s
}

type tokenKind int

const (
	tokEOF tokenKind = iota
	tokIdent
	tokString
	tokNumber
	tokSymbol
)

type token struct {
	kind tokenKind
	text string
}

// maxTableDepth is how deep a table can nest before the rest is unreadable, as in Lua.
const maxTableDepth = 200

type luaScanner struct {
	src    string
	pos    int
	depth  int
	failed bool // the source nests too deep or ends inside a table
}

func (l *luaScanner) skipSpace() {
	for l.pos < len(l.src) {
		c := l.src[l.pos]
		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			l.pos++
		case strings.HasPrefix(l.src[l.pos:], "--"):
			l.pos += 2
			if level, ok := l.longBracketLevel(); ok {
				l.skipLongBracket(level)
				continue
			}
			for l.pos < len(l.src) && l.src[l.pos] != '\n' {
				l.pos++
			}
		default:
			return
		}
	}
}

// longBracketLevel reports whether a [[ or [=[ opener starts at the position, and its level.
func (l *luaScanner) longBracketLevel() (int, bool) {
	i := l.pos
	if i >= len(l.src) || l.src[i] != '[' {
		return 0, false
	}
	i++
	level := 0
	for i < len(l.src) && l.src[i] == '=' {
		level++
		i++
	}
	if i < len(l.src) && l.src[i] == '[' {
		return level, true
	}
	return 0, false
}

// skipLongBracket moves past a long bracket and returns its content.
func (l *luaScanner) skipLongBracket(level int) string {
	start := l.pos + level + 2
	closer := "]" + strings.Repeat("=", level) + "]"
	end := strings.Index(l.src[start:], closer)
	if end < 0 {
		l.pos = len(l.src)
		return l.src[start:]
	}
	l.pos = start + end + len(closer)
	return l.src[start : start+end]
}

func isIdentStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func (l *luaScanner) next() token {
	l.skipSpace()
	if l.pos >= len(l.src) {
		return token{kind: tokEOF}
	}
	c := l.src[l.pos]
	switch {
	case isIdentStart(c):
		start := l.pos
		for l.pos < len(l.src) && (isIdentStart(l.src[l.pos]) || isDigit(l.src[l.pos])) {
			l.pos++
		}
		return token{kind: tokIdent, text: l.src[start:l.pos]}
	case isDigit(c) || c == '.' && l.pos+1 < len(l.src) && isDigit(l.src[l.pos+1]):
		start := l.pos
		for l.pos < len(l.src) && (isDigit(l.src[l.pos]) || isIdentStart(l.src[l.pos]) || l.src[l.pos] == '.') {
			l.pos++
		}
		return token{kind: tokNumber, text: l.src[start:l.pos]}
	case c == '"' || c == '\'':
		return token{kind: tokString, text: l.readQuoted(c)}
	case c == '[':
		if level, ok := l.longBracketLevel(); ok {
			content := l.skipLongBracket(level)
			content = strings.TrimPrefix(strings.TrimPrefix(content, "\r"), "\n")
			return token{kind: tokString, text: content}
		}
	}
	for _, two := range []string{"..", "==", "~=", "<=", ">=", "::"} {
		if strings.HasPrefix(l.src[l.pos:], two) {
			l.pos += 2
			return token{kind: tokSymbol, text: two}
		}
	}
	l.pos++
	return token{kind: tokSymbol, text: string(c)}
}

func (l *luaScanner) readQuoted(quote byte) string {
	l.pos++
	var b strings.Builder
	for l.pos < len(l.src) {
		c := l.src[l.pos]
		switch {
		case c == quote:
			l.pos++
			return b.String()
		case c == '\n':
			return b.String()
		case c == '\\' && l.pos+1 < len(l.src):
			l.pos++
			l.readEscape(&b)
		default:
			b.WriteByte(c)
			l.pos++
		}
	}
	return b.String()
}

func (l *luaScanner) readEscape(b *strings.Builder) {
	c := l.src[l.pos]
	l.pos++
	switch c {
	case 'n':
		b.WriteByte('\n')
	case 't':
		b.WriteByte('\t')
	case 'r':
		b.WriteByte('\r')
	case 'a':
		b.WriteByte('\a')
	case 'b':
		b.WriteByte('\b')
	case 'f':
		b.WriteByte('\f')
	case 'v':
		b.WriteByte('\v')
	case '\n':
		b.WriteByte('\n')
	case 'z':
		for l.pos < len(l.src) && strings.IndexByte(" \t\r\n", l.src[l.pos]) >= 0 {
			l.pos++
		}
	case 'x':
		if v, n := hexByte(l.src[l.pos:]); n > 0 {
			b.WriteByte(v)
			l.pos += n
		}
	default:
		if isDigit(c) {
			v := int(c - '0')
			for n := 0; n < 2 && l.pos < len(l.src) && isDigit(l.src[l.pos]); n++ {
				v = v*10 + int(l.src[l.pos]-'0')
				l.pos++
			}
			b.WriteByte(byte(v))
			return
		}
		b.WriteByte(c)
	}
}

func hexByte(s string) (byte, int) {
	var v byte
	n := 0
	for n < 2 && n < len(s) {
		c := s[n]
		switch {
		case isDigit(c):
			v = v<<4 | (c - '0')
		case c >= 'a' && c <= 'f':
			v = v<<4 | (c - 'a' + 10)
		case c >= 'A' && c <= 'F':
			v = v<<4 | (c - 'A' + 10)
		default:
			return v, n
		}
		n++
	}
	return v, n
}

// continuesExpression reports whether the token after a value goes on with an
// expression, as in "1.0-" .. rev or f("x"), which makes the value not plain data.
func (l *luaScanner) continuesExpression() bool {
	save := l.pos
	defer func() { l.pos = save }()
	tok := l.next()
	if tok.kind == tokString {
		return true // a call such as f "x"
	}
	if tok.kind == tokIdent {
		return tok.text == "and" || tok.text == "or"
	}
	if tok.kind != tokSymbol {
		return false
	}
	switch tok.text {
	case "..", ".", "(", "[", ":", "+", "-", "*", "/", "%", "^", "==", "~=", "<", ">", "<=", ">=", "#":
		return true
	}
	return false
}

// parseValue reads a string, number, boolean, nil or table of those.
func (l *luaScanner) parseValue() (any, bool) {
	tok := l.next()
	switch tok.kind {
	case tokString:
		return tok.text, true
	case tokNumber:
		return tok.text, true
	case tokIdent:
		switch tok.text {
		case "true":
			return true, true
		case "false":
			return false, true
		case "nil":
			return nil, true
		}
	case tokSymbol:
		if tok.text == "{" {
			return l.parseTable()
		}
	}
	return nil, false
}

// parseTable reads a table constructor whose opening brace is already read. An
// entry that is not plain data, such as a call or a concatenation, is left out
// and the rest of the table is still read.
func (l *luaScanner) parseTable() (*luaTable, bool) {
	l.depth++
	defer func() { l.depth-- }()
	if l.depth > maxTableDepth {
		l.failed = true
		return nil, false
	}
	t := &luaTable{fields: make(map[string]any)}
	for {
		save := l.pos
		tok := l.next()
		switch {
		case tok.kind == tokEOF:
			l.failed = true
			return nil, false
		case tok.kind == tokSymbol && tok.text == "}":
			return t, true
		case tok.kind == tokSymbol && (tok.text == "," || tok.text == ";"):
			continue
		}

		key := ""
		if tok.kind == tokIdent {
			afterName := l.pos
			if eq := l.next(); eq.kind == tokSymbol && eq.text == "=" {
				key = tok.text
			} else {
				l.pos = afterName
			}
		}
		if key == "" {
			l.pos = save
		}
		entryStart := l.pos
		value, ok := l.parseValue()
		if ok && !l.continuesExpression() {
			if key != "" {
				t.fields[key] = value
			} else {
				t.list = append(t.list, value)
			}
			continue
		}
		if l.failed {
			return nil, false
		}
		if key != "" {
			delete(t.fields, key)
		}
		if !ok {
			l.pos = entryStart
		}
		if !l.skipEntry() {
			l.failed = true
			return nil, false
		}
	}
}

// skipEntry moves past a table entry that is not plain data, up to the comma,
// semicolon or closing brace that ends it, which is left to be read. It reports
// false at the end of the source.
func (l *luaScanner) skipEntry() bool {
	depth := 0
	for {
		before := l.pos
		tok := l.next()
		switch {
		case tok.kind == tokEOF:
			return false
		case tok.kind == tokSymbol && (tok.text == "{" || tok.text == "(" || tok.text == "["):
			depth++
		case tok.kind == tokSymbol && tok.text == "}":
			if depth == 0 {
				l.pos = before
				return true
			}
			depth--
		case tok.kind == tokSymbol && (tok.text == ")" || tok.text == "]"):
			// A closer with nothing open is read and dropped, so that the
			// scan always moves forward.
			if depth > 0 {
				depth--
			}
		case tok.kind == tokSymbol && (tok.text == "," || tok.text == ";") && depth == 0:
			l.pos = before
			return true
		case tok.kind == tokIdent && isBlockOpener(tok.text):
			depth++
		case tok.kind == tokIdent && (tok.text == "end" || tok.text == "until"):
			depth--
		}
	}
}
