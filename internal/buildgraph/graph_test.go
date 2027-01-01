package buildgraph

import (
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/testtree"
)

func load(t *testing.T, files map[string]string) *Graph {
	t.Helper()
	graph, err := Load(testtree.Write(t, t.TempDir(), files))
	if err != nil {
		t.Fatal(err)
	}
	return graph
}

func expect(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: got %v, want %v", what, got, want)
	}
}

func TestEvaluate(t *testing.T) {
	g := load(t, map[string]string{
		"a/BUILD.bazel": `load("@rules_cc//cc:defs.bzl", "cc_library")
load(":lists.bzl", "HEADERS", "targets")

package(default_visibility = ["//visibility:public"])

cc_library(
    name = "l",
    srcs = glob(["**/*.c"], exclude = ["x*.c"]) + select({":linux": ["linux.c"], "//conditions:default": ["other.c"]}),
    hdrs = HEADERS,
    deps = [d for d in ["@b", "@b//c"]],
)

targets()
`,
		"a/lists.bzl": `load("@rules_cc//cc:defs.bzl", "cc_binary")

HEADERS = ["l.h"]

def targets():
    cc_binary(name = "b")
    native.filegroup(name = "f", srcs = native.glob(["*.h"]))
`,
		"a/x.c": "", "a/y.c": "", "a/s/z.c": "", "a/l.h": "", "a/p/BUILD.bazel": "", "a/p/not.c": "",
	})
	expect(t, "targets", slices.Sorted(maps.Keys(g.Rules)), []string{"a/b", "a/f", "a/l"})
	expect(t, "srcs", slices.Sorted(slices.Values(g.Rules["a/l"].Attributes["srcs"])), []string{"linux.c", "other.c", "s/z.c", "y.c"})
	expect(t, "hdrs", g.Rules["a/l"].Attributes["hdrs"], []string{"l.h"})
	expect(t, "glob() of a function", g.Rules["a/f"].Attributes["srcs"], []string{"l.h"})
	expect(t, "missing", g.Missing, map[string][]string{"a/l": {"linux.c", "other.c"}})
	expect(t, "repositories", g.Repositories(), []string{"@b"})
	expect(t, "compiled", g.Compiled(), map[string]bool{"a/linux.c": true, "a/other.c": true, "a/s/z.c": true, "a/y.c": true})
}

func TestEscapedBytes(t *testing.T) {
	g := load(t, map[string]string{"BUILD.bazel": `x(name = "a", outs = ["\303\251", "\\303", "\n\"", "\101"])`})
	expect(t, "outs", g.Rules["a"].Attributes["outs"], []string{"é", `\303`, "\n\"", "A"})
}

func TestResolve(t *testing.T) {
	for label, want := range map[string]string{
		":n": "p/n", "s/n": "p/s/n", "//q:n": "q/n", "//q/r": "q/r/r", "//:n": "n",
		"@x": "@x//x", "@x//:n": "@x//n", "@x//q:n": "@x//q/n", "@@x+//q": "@@x+//q/q",
	} {
		expect(t, label, resolve("p", label), want)
	}
}

func TestInvisible(t *testing.T) {
	g := load(t, map[string]string{
		"BUILD.bazel": `
cc_library(name = "public", hdrs = ["inc/public.h"], includes = ["inc"])
cc_library(name = "private", hdrs = ["src/private.h"], includes = ["src"])
cc_library(name = "l", hdrs = ["l.h"], deps = [":public"], implementation_deps = [":private"], srcs = ["l.c"])
cc_binary(name = "b", srcs = ["b.c", "b.h"], deps = [":alias"])
alias(name = "alias", actual = ":l")
write_file(name = "w", out = "gen/first.h", content = ["#include <generated.h>"])
genrule(name = "g", outs = ["gen/generated.h"])
cc_library(name = "gen", hdrs = [":g"], includes = ["gen"])
cc_test(name = "t", srcs = ["t.c"], copts = ["-include", "gen/first.h"])
cc_binary(name = "directory", srcs = ["d.c", "inc/public.h"])
`,
		"inc/public.h":  "",
		"src/private.h": "",
		"l.h":           "#include \"public.h\"\n",
		"l.c":           "#include \"l.h\"\n#include <private.h>\n#include <stdio.h>\n/*\n#include \"b.h\"\n*/\n",
		"b.h":           "  # include \"l.h\"\n",
		"b.c":           "#include \"b.h\"\n#include <private.h>\n#include <vector>\n",
		"t.c":           "#include \"b.h\"\n",
		"d.c":           "#include <public.h>\n#include \"inc/public.h\"",
	})
	expect(t, "invisible", g.Invisible, map[string][]string{"b": {"private.h"}, "directory": {"public.h"}, "t": {"b.h", "generated.h", "l.h", "public.h"}})
	expect(t, "unresolved", g.Unresolved, map[string][]string{"l": {"stdio.h"}})
	expect(t, "directories", g.SearchedBy()["alias"], map[string]bool{"inc": true})
}

func TestWorkspace(t *testing.T) {
	library := func(attribute string) *Graph {
		// As in protobuf, l has the header itself but not the directory.
		return load(t, map[string]string{
			"BUILD.bazel": `
cc_library(name = "headers", hdrs = ["src/x/message.h"], strip_include_prefix = "src")
cc_library(name = "l", hdrs = ["src/x/message.h"], ` + attribute + ` = [":headers"])
`,
			"src/x/message.h": "",
		})
	}
	user := load(t, map[string]string{
		"BUILD.bazel": `
cc_library(name = "u", srcs = ["u.c"], deps = ["@library//:l"])
cc_library(name = "v", deps = ["@library//:gone", "@unknown//:x"])
`,
		"u.c": "#include <x/message.h>\n#include <unistd.h>\n",
	})
	w := Workspace{"@library": library("deps"), "@user": user}
	expect(t, "public", w.Invisible("@user"), map[string][]string{})
	expect(t, "missing", w.Missing("@user"), map[string][]string{"v": {"@library//:gone"}})
	w["@library"] = library("implementation_deps")
	expect(t, "private", w.Invisible("@user"), map[string][]string{"u": {"x/message.h"}})
}
