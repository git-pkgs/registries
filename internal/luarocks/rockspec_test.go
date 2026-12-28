package luarocks

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseRockspec(t *testing.T) {
	tests := map[string]struct {
		src  string
		want rockspec
	}{
		"plain fields": {
			`package = "a"
version = "1.0-1"
source = { url = "git+https://github.com/o/a.git", tag = "v1.0" }
description = { summary = "A thing", homepage = "https://a.example", license = "MIT", maintainer = "me" }
dependencies = { "lua >= 5.1", "b" }`,
			rockspec{Package: "a", Version: "1.0-1", Source: rockspecSource{URL: "git+https://github.com/o/a.git", Tag: "v1.0"},
				Description:  rockspecDescription{Summary: "A thing", Homepage: "https://a.example", License: "MIT", Maintainer: "me"},
				Dependencies: []string{"lua >= 5.1", "b"}},
		},
		"comments and long strings": {
			"-- a comment\npackage = 'a' --[[ inline ]]\n--[==[ block\npackage = 'wrong'\n]==]\nversion = [[1.0-1]]\ndescription = { detailed = [[\nfirst\nsecond]] }",
			rockspec{Package: "a", Version: "1.0-1", Description: rockspecDescription{Detailed: "first\nsecond"}},
		},
		"escapes": {
			`description = { summary = "tab\there \"quoted\" \65\x42 \z
	next" }`,
			rockspec{Description: rockspecDescription{Summary: "tab\there \"quoted\" AB next"}},
		},
		"a computed value is skipped": {
			`local rev = "1"
package = "a"
version = "1.0-" .. rev
description = { summary = "A" .. "B", license = "MIT" }
dependencies = { "lua", name_of("x") }`,
			rockspec{Package: "a", Description: rockspecDescription{License: "MIT"}, Dependencies: []string{"lua"}},
		},
		"a local function and blocks are skipped": {
			`local function plat(p)
  local version = "wrong"
  if p then
    for i = 1, 3 do version = "wrong" end
  else
    while false do end
  end
  repeat until true
  return { package = "wrong" }
end
package = "a"
version = "2.0-1"`,
			rockspec{Package: "a", Version: "2.0-1"},
		},
		"assignments inside build are not read": {
			`package = "a"
build = { type = "builtin", modules = { a = "a.lua" }, install = { bin = { "x" } } }
version = "1.0-1"`,
			rockspec{Package: "a", Version: "1.0-1"},
		},
		"a computed entry leaves the other entries of its table": {
			`description = { summary = "A", homepage = "https://" .. host, license = "MIT", detailed = f(1, { 2 }) }
dependencies = { "b", name_of("x"), "c", function() return 1 end, "d" }`,
			rockspec{Description: rockspecDescription{Summary: "A", License: "MIT"}, Dependencies: []string{"b", "c", "d"}},
		},
		"a later computed assignment replaces an earlier literal": {
			`dependencies = { "a" }
dependencies = make_dependencies()
license = "MIT"
license = pick()
description = { summary = "A", summary = f() }`,
			rockspec{},
		},
		"a later literal assignment replaces an earlier one": {
			`version = "1.0-1"
version = "2.0-1"`,
			rockspec{Version: "2.0-1"},
		},
		"a call is not a string": {
			`package = f "a"
version = "1.0-1"`,
			rockspec{Version: "1.0-1"},
		},
		"a local variable is not a field": {
			`local dependencies = { "x" }
package = "a"`,
			rockspec{Package: "a"},
		},
		"a field of another table is not a field": {
			`dependencies = { "real" }
scratch.dependencies = { "unrelated" }
scratch:version = "x"`,
			rockspec{Dependencies: []string{"real"}},
		},
		"a string that reads like a keyword does not hide the next field": {
			`local root = "."
local word = "local"
dependencies = { "new" }`,
			rockspec{Dependencies: []string{"new"}},
		},
		"a loop variable is not a field": {
			`for version = 1, 3 do end
package = "a"`,
			rockspec{Package: "a"},
		},
		"labels": {
			`description = { summary = "A", labels = { "json", "parser" } }`,
			rockspec{Description: rockspecDescription{Summary: "A", Labels: []string{"json", "parser"}}},
		},
		"an unterminated table does not hang": {
			`package = "a"
dependencies = { "b", `,
			rockspec{Package: "a"},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if got := parseRockspec(tt.src); !reflect.DeepEqual(*got, tt.want) {
				t.Errorf("parseRockspec = %+v, want %+v", *got, tt.want)
			}
		})
	}
}

func TestParseRecordedRockspecs(t *testing.T) {
	tests := map[string]rockspec{
		"luasocket-3.1.0-1.rockspec": {Package: "LuaSocket", Version: "3.1.0-1", Source: rockspecSource{URL: "git+https://github.com/lunarmodules/luasocket.git", Tag: "v3.1.0"},
			Description:  rockspecDescription{Summary: "Network support for the Lua language", Homepage: "https://github.com/lunarmodules/luasocket", License: "MIT"},
			Dependencies: []string{"lua >= 5.1"}},
		"dkjson-2.11-1.rockspec": {Package: "dkjson", Version: "2.11-1", Source: rockspecSource{URL: "https://dkolf.de/dkjson-lua/dkjson-2.11.tar.gz"},
			Description:  rockspecDescription{Summary: "David Kolf's JSON module for Lua", Homepage: "https://dkolf.de/dkjson-lua/", License: "MIT/X11"},
			Dependencies: []string{"lua >= 5.1, < 5.6"}},
	}
	for file, want := range tests {
		t.Run(file, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata", file))
			if err != nil {
				t.Fatal(err)
			}
			got := *parseRockspec(string(data))
			got.Description.Detailed = "" // long and not under test
			if !reflect.DeepEqual(got, want) {
				t.Errorf("parseRockspec = %+v, want %+v", got, want)
			}
		})
	}
}

func TestParseRockspecTerminatesOnStrayClosers(t *testing.T) {
	for name, src := range map[string]string{
		"paren in a table":   `dependencies = { ) }`,
		"bracket in a table": `dependencies = { ] , "b" }`,
		"closers at the end": `package = "a"
description = { summary = "A", ) ) ] }`,
		"nested": `dependencies = { { ) }, "c" }`,
	} {
		t.Run(name, func(t *testing.T) {
			done := make(chan *rockspec, 1)
			go func() { done <- parseRockspec(src) }()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("parseRockspec did not return")
			}
		})
	}
}

func TestParseRockspecLimitsNesting(t *testing.T) {
	nested := func(depth int, closed bool) string {
		src := "package = \"a\"\ndependencies = " + strings.Repeat("{", depth)
		if closed {
			src += strings.Repeat("}", depth)
		}
		return src + "\nversion = \"1\""
	}
	if got := parseRockspec(nested(maxTableDepth, true)); got.Package != "a" || got.Version != "1" {
		t.Errorf("a table at the cap = %+v", got)
	}

	// Each level is a table followed by an operator, so it is skipped as a whole.
	skipped := strings.Repeat(`"a",`, 500_000)
	for range maxTableDepth {
		skipped = "{ " + skipped + " } .. x"
	}

	t.Run("a large table skipped at every level", func(t *testing.T) {
		done := make(chan *rockspec, 1)
		go func() { done <- parseRockspec("package = \"a\"\ndependencies = " + skipped + "\nversion = \"1\"") }()
		select {
		case got := <-done:
			if got.Package != "a" || got.Version != "1" {
				t.Errorf("parseRockspec = %+v, want the fields before and after the table", got)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("parseRockspec read the table again at every level")
		}
	})

	for name, src := range map[string]string{
		"one past the cap":              nested(maxTableDepth+1, true),
		"unclosed past the cap":         nested(maxTableDepth+1, false),
		"unclosed and a million levels": nested(1_000_000, false),
	} {
		t.Run(name, func(t *testing.T) {
			done := make(chan *rockspec, 1)
			go func() { done <- parseRockspec(src) }()
			select {
			case got := <-done:
				if got.Package != "a" || got.Version != "" {
					t.Errorf("parseRockspec = %+v, want the fields before the table and none after", got)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("parseRockspec did not return")
			}
		})
	}
}
