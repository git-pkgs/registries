package haxelib

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestSerializeCall(t *testing.T) {
	tests := []struct {
		args []string
		want string
	}{
		{[]string{"openfl"}, "ay3:apiy5:infoshay6:openflh"},
		{[]string{"hello world"}, "ay3:apiy5:infoshay13:hello%20worldh"},
		{[]string{"a/b+c~d"}, "ay3:apiy5:infoshay13:a%2Fb%2Bc%7Edh"},
		{[]string{"é"}, "ay3:apiy5:infoshay6:%C3%A9h"},
		{nil, "ay3:apiy5:infoshah"},
	}
	for _, tt := range tests {
		if got := serializeCall([]string{"api", "infos"}, tt.args...); got != tt.want {
			t.Errorf("serializeCall(%q) = %q, want %q", tt.args, got, tt.want)
		}
	}
}

func TestParseResponse(t *testing.T) {
	tests := map[string]struct {
		body string
		want any
	}{
		"object with a string reference":    {"hxroy4:namey3:fooy5:aliasR1y1:ni42y1:fd1.5y1:tty1:bfg", map[string]any{"name": "foo", "alias": "foo", "n": 42, "f": 1.5, "t": true, "b": false}},
		"array and nulls":                   {"hxra" + "i1u2ni3h", []any{1, nil, nil, nil, 3}},
		"list":                              {"hxrly1:ah", []any{"a"}},
		"nested":                            {"hxray1:aoy1:bay1:chgh", []any{"a", map[string]any{"b": []any{"c"}}}},
		"escaped string":                    {"hxry15:a%20b%20%22c%22", "a b \"c\""},
		"null and zero and negative number": {"hxra" + "nzi-7h", []any{nil, 0, -7}},
		"date as text":                      {"hxrv2013-05-26 11:11:46", "2013-05-26 11:11:46"},
		"date as milliseconds":              {"hxrv1369566706000", "2013-05-26 11:11:46"},
		"trace lines are skipped":           {"hxty3:logy3:msg\nhxri5", 5},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := parseResponse(tt.body)
			if err != nil {
				t.Fatalf("parseResponse(%q) failed: %v", tt.body, err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parseResponse(%q) = %#v, want %#v", tt.body, got, tt.want)
			}
		})
	}
}

func TestParseResponseException(t *testing.T) {
	for _, body := range []string{"hxrxy40:No%20such%20Project%20%3A%20nonexistent9", "hxey40:No%20such%20Project%20%3A%20nonexistent9"} {
		_, err := parseResponse(body)
		var remote *remoteException
		if !errors.As(err, &remote) || remote.message != "No such Project : nonexistent9" {
			t.Errorf("parseResponse(%q) error = %v, want the remote exception", body, err)
		}
	}
}

func TestParseResponseRejectsBadInput(t *testing.T) {
	deep := "hxr" + strings.Repeat("a", 100000) + strings.Repeat("h", 100000)
	tests := map[string]string{
		"not remoting":           "<html>Bad gateway</html>",
		"empty":                  "",
		"nothing after hxr":      "hxr",
		"string too long":        "hxry99:short",
		"bad length":             "hxryx:short",
		"missing colon":          "hxry3abc",
		"reference too large":    "hxrR5",
		"unsupported type":       "hxrc3:Foo",
		"unterminated array":     "hxray1:a",
		"unterminated object":    "hxroy1:ai1",
		"object key not text":    "hxroi1i2g",
		"bad escape":             "hxry3:%zz",
		"too many nulls":         "hxrau99999999h",
		"deeply nested":          deep,
		"short date":             "hxrv2013-05",
		"date that is no number": "hxrvabc",
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			if v, err := parseResponse(body); err == nil {
				t.Errorf("parseResponse(%q) = %#v, want an error", body, v)
			}
		})
	}
}
