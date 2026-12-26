package haxelib

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// lib.haxe.org serves its API over Haxe remoting. A call is a serialized
// array holding the path of the method and then its arguments, and the reply
// is a serialized result. This file reads and writes the few types that
// involves, as described in haxe.Serializer and haxe.Unserializer.

// maxDepth bounds how deeply a reply can nest, since it comes from the network.
const maxDepth = 64

// remoteException is an exception thrown by the remote method, for example
// "No such Project : name".
type remoteException struct {
	message string
}

func (e *remoteException) Error() string {
	return e.message
}

// serializeString writes a string in the Haxe serialization format.
func serializeString(s string) string {
	// StringTools.urlEncode leaves letters, digits, '-', '_' and '.' as they are.
	// url.QueryEscape also keeps '~' and writes a space as '+'.
	escaped := strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
	escaped = strings.ReplaceAll(escaped, "~", "%7E")
	return "y" + strconv.Itoa(len(escaped)) + ":" + escaped
}

// serializeCall builds the __x value for calling path with string arguments.
func serializeCall(path []string, args ...string) string {
	var b strings.Builder
	b.WriteString("a")
	for _, p := range path {
		b.WriteString(serializeString(p))
	}
	b.WriteString("h")
	b.WriteString("a")
	for _, arg := range args {
		b.WriteString(serializeString(arg))
	}
	b.WriteString("h")
	return b.String()
}

// parseResponse reads a remoting reply, which is one line for the result or
// the exception, after any lines of server traces. A thrown exception is
// returned as an error.
func parseResponse(body string) (any, error) {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case strings.HasPrefix(line, "hxr"):
			u := &unserializer{src: line[len("hxr"):]}
			v, err := u.value(0)
			if err != nil {
				return nil, err
			}
			return v, nil
		case strings.HasPrefix(line, "hxe"):
			u := &unserializer{src: line[len("hxe"):]}
			v, err := u.value(0)
			if err != nil {
				return nil, err
			}
			return nil, &remoteException{message: fmt.Sprint(v)}
		}
	}
	return nil, errors.New("haxelib: reply is not a remoting response")
}

// unserializer reads the Haxe serialization format. Objects are read as
// map[string]any, arrays and lists as []any, and integers as int.
type unserializer struct {
	src   string
	pos   int
	cache []string // strings seen so far, which R refers back to
}

func (u *unserializer) errorf(format string, args ...any) error {
	return fmt.Errorf("haxelib: invalid serialized value at %d: %s", u.pos, fmt.Sprintf(format, args...))
}

func (u *unserializer) readByte() (byte, error) {
	if u.pos >= len(u.src) {
		return 0, u.errorf("unexpected end")
	}
	c := u.src[u.pos]
	u.pos++
	return c, nil
}

// readInt reads an optionally negative decimal number.
func (u *unserializer) readInt() (int, error) {
	start := u.pos
	if u.pos < len(u.src) && u.src[u.pos] == '-' {
		u.pos++
	}
	for u.pos < len(u.src) && u.src[u.pos] >= '0' && u.src[u.pos] <= '9' {
		u.pos++
	}
	n, err := strconv.Atoi(u.src[start:u.pos])
	if err != nil {
		return 0, u.errorf("bad number %q", u.src[start:u.pos])
	}
	return n, nil
}

// readFloat reads the characters of a float.
func (u *unserializer) readFloat() (float64, error) {
	start := u.pos
	for u.pos < len(u.src) && strings.IndexByte("+-.eE0123456789", u.src[u.pos]) >= 0 {
		u.pos++
	}
	f, err := strconv.ParseFloat(u.src[start:u.pos], 64)
	if err != nil {
		return 0, u.errorf("bad float %q", u.src[start:u.pos])
	}
	return f, nil
}

func (u *unserializer) readString() (string, error) {
	n, err := u.readInt()
	if err != nil {
		return "", err
	}
	if c, err := u.readByte(); err != nil || c != ':' {
		return "", u.errorf("expected ':'")
	}
	if n < 0 || n > len(u.src)-u.pos {
		return "", u.errorf("string of %d bytes does not fit", n)
	}
	raw := u.src[u.pos : u.pos+n]
	u.pos += n
	s, err := url.PathUnescape(raw)
	if err != nil {
		return "", u.errorf("bad escape in string: %v", err)
	}
	u.cache = append(u.cache, s)
	return s, nil
}

// value reads one value.
func (u *unserializer) value(depth int) (any, error) {
	if depth > maxDepth {
		return nil, u.errorf("nested deeper than %d", maxDepth)
	}
	c, err := u.readByte()
	if err != nil {
		return nil, err
	}
	switch c {
	case 'n':
		return nil, nil
	case 't':
		return true, nil
	case 'f':
		return false, nil
	case 'z':
		return 0, nil
	case 'i':
		return u.readInt()
	case 'd':
		return u.readFloat()
	case 'k', 'm', 'p':
		return nil, nil // NaN and the infinities, which the API does not send
	case 'y':
		return u.readString()
	case 'R':
		n, err := u.readInt()
		if err != nil {
			return nil, err
		}
		if n < 0 || n >= len(u.cache) {
			return nil, u.errorf("string reference %d is out of range", n)
		}
		return u.cache[n], nil
	case 'v':
		return u.date()
	case 'a':
		return u.array(depth)
	case 'l':
		return u.list(depth)
	case 'o':
		return u.object(depth)
	case 'x':
		v, err := u.value(depth + 1)
		if err != nil {
			return nil, err
		}
		return nil, &remoteException{message: fmt.Sprint(v)}
	}
	return nil, u.errorf("unsupported type %q", c)
}

// dateLength is the length of a date written as text, such as 2013-05-26 11:11:46.
const dateLength = 19

// date reads a date, which Haxe writes as text or, in a newer form, as
// milliseconds since 1970. Both are returned as text in the first form.
func (u *unserializer) date() (any, error) {
	if u.pos+5 <= len(u.src) && u.src[u.pos+4] == '-' {
		if u.pos+dateLength > len(u.src) {
			return nil, u.errorf("unexpected end in a date")
		}
		d := u.src[u.pos : u.pos+dateLength]
		u.pos += dateLength
		return d, nil
	}
	ms, err := u.readFloat()
	if err != nil {
		return nil, err
	}
	return time.UnixMilli(int64(ms)).UTC().Format(dateLayout), nil
}

// array reads values up to the closing h. A u followed by a count stands for
// that many nulls.
func (u *unserializer) array(depth int) ([]any, error) {
	result := []any{}
	for {
		if u.pos < len(u.src) && u.src[u.pos] == 'h' {
			u.pos++
			return result, nil
		}
		if u.pos < len(u.src) && u.src[u.pos] == 'u' {
			u.pos++
			n, err := u.readInt()
			if err != nil {
				return nil, err
			}
			if n < 0 || n > len(u.src) {
				return nil, u.errorf("%d nulls do not fit", n)
			}
			result = append(result, make([]any, n)...)
			continue
		}
		v, err := u.value(depth + 1)
		if err != nil {
			return nil, err
		}
		result = append(result, v)
	}
}

func (u *unserializer) list(depth int) ([]any, error) {
	result := []any{}
	for {
		if u.pos < len(u.src) && u.src[u.pos] == 'h' {
			u.pos++
			return result, nil
		}
		v, err := u.value(depth + 1)
		if err != nil {
			return nil, err
		}
		result = append(result, v)
	}
}

// object reads field name and value pairs up to the closing g.
func (u *unserializer) object(depth int) (map[string]any, error) {
	result := map[string]any{}
	for {
		if u.pos < len(u.src) && u.src[u.pos] == 'g' {
			u.pos++
			return result, nil
		}
		key, err := u.value(depth + 1)
		if err != nil {
			return nil, err
		}
		name, ok := key.(string)
		if !ok {
			return nil, u.errorf("object field name is %T, not a string", key)
		}
		v, err := u.value(depth + 1)
		if err != nil {
			return nil, err
		}
		result[name] = v
	}
}
