package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/ir"
	"github.com/sstriker/buildstream-bazel/internal/manifest"
)

func sharedTree(f *builtTreeFixture) *builtTree {
	tree := f.tree()
	tree.environment.SharedLibraries = true
	return tree
}

func TestSharedLibraries(t *testing.T) {
	f := newBuiltTreeFixture(t, "common.c", "a.c", "b.c", "main.c", "a.map", "common.o", "a.o", "b.o", "main.o", "libcommon.a", "libb.so.1.0", "liba.so.2", "prog")
	for _, name := range []string{"common", "a", "b", "main"} {
		f.run("", "gcc -fPIC -c "+name+".c -o "+name+".o")
	}
	f.run("", "ar cr libcommon.a common.o")
	f.run("", "gcc -shared -Wl,-soname,libb.so.1 -o libb.so.1.0 b.o libcommon.a")
	f.run("", "gcc -shared -Wl,-soname -Wl,liba.so.2 -Wl,--version-script=a.map -Wl,-z,nodelete -Wl,-z,relro -o liba.so.2 a.o -L. -lb libcommon.a -lm")
	f.run("", "gcc -o prog main.o -Wl,-rpath,/usr/lib/x:"+f.root+" -L. -la -lb")
	tree := sharedTree(f)
	targets := f.convert(tree)
	a, b, program := targets["a"], targets["b"], targets["prog"]
	if a.SharedLibName != "liba.so.2" || b.SharedLibName != "libb.so.1" {
		t.Errorf("the names are %s and %s", a.SharedLibName, b.SharedLibName)
	}
	expectList(t, "options", a.SharedLibUserLinkFlags, "-Wl,-soname,liba.so.2", "-Wl,--version-script=$(location a.map)", "-Wl,-z,nodelete", "-lm")
	expectList(t, "inputs", a.SharedLibAdditionalLinkerInputs, "a.map")
	expectList(t, "libraries of a", a.SharedLibDynamicDeps, ":b_shared")
	expectList(t, "libraries of the program", program.DynamicDeps, ":a_shared", ":b_shared")
	expectList(t, "options of the program", program.LinkOpts, "-Wl,-rpath,/usr/lib/x")
	expectList(t, "tags", targets["common_objects_0"].Tags, linkableMoreThanOnce)
	expectList(t, "tags", targets["a_objects_0"].Tags)
	built := tree.builtBy()
	for output, label := range map[string]string{"liba.so.2": "//:a_shared", "libb.so.1.0": "//:b_shared", "libcommon.a": "//:common", "prog": "//:prog"} {
		if built[output] != label {
			t.Errorf("%s is from %s", output, built[output])
		}
	}
}

// TestSharedLibraries_Imported is about those of other elements.
func TestSharedLibraries_Imported(t *testing.T) {
	for _, linkedStatically := range []bool{false, true} {
		f := newBuiltTreeFixture(t, "main.c", "prog")
		f.run("", "gcc -o prog main.c -lz")
		tree := sharedTree(f)
		var err error
		tree.imports, err = manifest.Index(&manifest.Imports{Version: 1, Elements: []*manifest.Element{{Name: "z", Exports: []*manifest.Export{{
			CMakeTarget: "z::z", BazelLabel: "@z//:library_z", SharedLabel: "@z//:shared_z", LinkLibraries: []string{"z"}, LinkedStatically: linkedStatically,
		}}}}})
		if err != nil {
			t.Fatal(err)
		}
		targets := f.convert(tree)
		expectList(t, "libraries", targets["prog"].DynamicDeps, "@z//:shared_z")
		if _, known := tree.builtBy()["prog"]; known == linkedStatically {
			t.Errorf("the program is the same as the original: %v", known)
		}
	}
}

func TestStandalone(t *testing.T) {
	pkg := &ir.Package{Targets: []ir.Target{
		{Name: "prog", Kind: ir.KindCCBinary, Srcs: []string{"main.c"}, Deps: []string{":a"}, DynamicDeps: []string{":a_shared"}},
		{Name: "static", Kind: ir.KindCCBinary, Srcs: []string{"main.c"}},
	}}
	names := map[string]bool{"prog": true, "static": true}
	if name := standalone(pkg, "static", names); name != "static" {
		t.Errorf("got %s", name)
	}
	for range 2 {
		if name := standalone(pkg, "prog", names); name != "prog_standalone" {
			t.Errorf("got %s", name)
		}
	}
	var described []string
	for _, target := range pkg.Targets {
		described = append(described, strings.Join(slices.Concat([]string{target.Name}, target.Srcs, target.Deps, target.DynamicDeps), " "))
	}
	expectList(t, "targets", described,
		"prog :prog_objects_0 :a :a_shared", "static main.c", "prog_objects_0 main.c", "prog_standalone :prog_objects_0 :a")
}
