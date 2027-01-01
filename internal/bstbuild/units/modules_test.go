package units

import (
	"slices"
	"testing"
)

func TestModules(t *testing.T) {
	for code, want := range map[string][]string{
		"module;\n#include <a.h>\nexport module std.compat;\nexport import std;\nimport <b.h>;\nimport \"c.h\";\n": {"std.compat", "std"},
		"export module a:b;\nimport :c;\n":                               {"a:b", "a:c"},
		"module a:b;\n":                                                  {"a:b"},
		"module a;\nimport b [[x]];\nmodule :private;\n":                 {"", "a", "b"},
		"int import;\nint module(int);\n// import x;\n#import \"y.h\"\n": {""},
	} {
		provided, imported := Modules([]byte(code))
		if got := append([]string{provided}, imported...); !slices.Equal(got, want) {
			t.Errorf("%q has %q instead of %q", code, got, want)
		}
	}
}
