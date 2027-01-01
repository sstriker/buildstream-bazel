package lower

import (
	"slices"
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/ir"
)

// TestMarkLinkedMoreThanOnce: only static libraries that are in a program more than once get
// tagged.
func TestMarkLinkedMoreThanOnce(t *testing.T) {
	library := func(name string, deps ...string) ir.Target {
		return ir.Target{Name: name, Kind: ir.KindCCLibrary, Srcs: []string{name + ".c"}, Deps: deps}
	}
	shared := func(name string, deps ...string) ir.Target {
		lib := library(name, deps...)
		lib.SharedLibName = "lib" + name + ".so"
		return lib
	}
	headers := library("headers")
	headers.Srcs = nil
	pkg := &ir.Package{Targets: []ir.Target{
		headers,
		library("base"),
		library("parser", ":base"),
		library("only_in_capi"),
		library("only_in_plugin"),
		library("in_both"),
		shared("capi", ":headers", ":parser", ":only_in_capi", ":in_both"),
		shared("plugin", ":capi", ":only_in_plugin", ":in_both"),
		// Uses the C interface, and some of what that's made from.
		{Name: "app", Kind: ir.KindCCBinary, Srcs: []string{"app.c"}, Deps: []string{":headers", ":capi", ":base"}},
		// Doesn't use a shared library.
		{Name: "other", Kind: ir.KindCCBinary, Srcs: []string{"other.c"}, Deps: []string{":only_in_capi", ":only_in_plugin"}},
	}}
	wireDynamicDeps(pkg)
	markLinkedMoreThanOnce(pkg)
	markLinkedMoreThanOnce(pkg) // adds no tag twice
	var tagged []string
	for _, target := range pkg.Targets {
		for _, tag := range target.Tags {
			tagged = append(tagged, target.Name+" "+tag)
		}
	}
	want := []string{"base LINKABLE_MORE_THAN_ONCE", "in_both LINKABLE_MORE_THAN_ONCE"}
	if !slices.Equal(tagged, want) {
		t.Errorf("got %q, want %q", tagged, want)
	}
}
