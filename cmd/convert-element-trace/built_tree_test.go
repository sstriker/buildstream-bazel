package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/ir"
	"github.com/sstriker/buildstream-bazel/internal/manifest"
)

// builtTreeFixture is a tree with the given files, and a trace to go with it.
type builtTreeFixture struct {
	t     *testing.T
	root  string
	trace strings.Builder
}

func newBuiltTreeFixture(t *testing.T, files ...string) *builtTreeFixture {
	t.Helper()
	f := &builtTreeFixture{t: t, root: filepath.Join(t.TempDir(), "tree")}
	for _, name := range files {
		f.write(filepath.Join(f.root, name), name)
	}
	return f
}

func (f *builtTreeFixture) write(path, body string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *builtTreeFixture) run(dir, command string) {
	argv := strings.Fields(command)
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = fmt.Sprintf("%q", a)
	}
	fmt.Fprintf(&f.trace, "cwd:%q  execve(%q, [%s], 0x0) = 0\n",
		filepath.Join(f.root, dir), "/usr/bin/"+argv[0], strings.Join(quoted, ", "))
}

func (f *builtTreeFixture) read(name string) {
	fmt.Fprintf(&f.trace, "openat(AT_FDCWD, %q, O_RDONLY) = ?\n", name)
}

func (f *builtTreeFixture) tree() *builtTree {
	return &builtTree{root: f.root, packagePath: "elements/x"}
}

func (f *builtTreeFixture) convert(tree *builtTree) map[string]ir.Target {
	f.t.Helper()
	pkg, err := tree.convert([]byte(f.trace.String()))
	if err != nil {
		f.t.Fatal(err)
	}
	targets := map[string]ir.Target{}
	for _, target := range pkg.Targets {
		targets[target.Name] = target
	}
	return targets
}

func expectList(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s = %q, want %q", what, got, want)
	}
}

func TestBuiltTree_FlagsPerFile(t *testing.T) {
	// Objects of a subdirectory that are compiled with other flags, and
	// copied before being archived, like those of zlib-ng.
	f := newBuiltTreeFixture(t, "a.c", "arch/b.c", "a.h", "build/config.h", "build/libx.a")
	f.run("build", "gcc -O2 -g -std=c11 -DNDEBUG -DX=1 -I.. -I. -I/opt/dep -MT a.o -MF a.d -MD -c -o a.o ../a.c")
	f.run("build/arch", "gcc -O2 -mavx2 -DX=1 -I../.. -c -o b.o ../../arch/b.c")
	f.run("build", "cp arch/b.o b.o")
	f.run("build", "ar rcs libx.a a.o b.o")
	f.read("a.h")
	f.read("a.c")
	f.read("build/config.h")
	f.read("build/conftest.h")
	targets := f.convert(f.tree())

	expectList(t, "headers", targets["internal_headers"].Hdrs, "a.h", "build/config.h")
	a, b := targets["x_objects_0"], targets["x_objects_1"]
	expectList(t, "srcs of a", a.Srcs, "a.c")
	expectList(t, "copts of a", a.Copts, "-Ielements/x", "-Ielements/x/build", "-std=c11")
	expectList(t, "defines of a", a.LocalDefines, "X=1")
	expectList(t, "srcs of b", b.Srcs, "arch/b.c")
	expectList(t, "copts of b", b.Copts, "-Ielements/x", "-mavx2")
	if !a.Alwayslink || !b.Alwayslink {
		t.Error("objects that may need each other should always be linked")
	}
	expectList(t, "deps", targets["x"].Deps, ":x_objects_0", ":x_objects_1")
}

func TestBuiltTree_IgnoresProbes(t *testing.T) {
	f := newBuiltTreeFixture(t, "main.c", "tool")
	f.run("", "gcc -o conftest conftest.c -lnothing")
	f.run("", "gcc -c conftest.c")
	f.run("", "gcc -o tool main.c")
	targets := f.convert(f.tree())
	if len(targets) != 1 {
		t.Errorf("got %d targets, want only the program", len(targets))
	}
	expectList(t, "srcs", targets["tool"].Srcs, "main.c")
}

func TestBuiltTree_SharedLibraryOnly(t *testing.T) {
	// Objects without -o, a versioned library, and programs that link with
	// it by path, like bzip2. The compiler has the target in its name.
	f := newBuiltTreeFixture(t, "lib.c", "main.c", "libfoo.so.1.0.8", "foo")
	f.run("", "x86_64-unknown-linux-gnu-gcc -fPIC -c lib.c")
	f.run("", "x86_64-unknown-linux-gnu-gcc -shared -Wl,-soname -Wl,libfoo.so.1 -o libfoo.so.1.0.8 lib.o -lm")
	f.run("", "x86_64-unknown-linux-gnu-gcc -o foo main.c libfoo.so.1.0.8")
	targets := f.convert(f.tree())
	expectList(t, "srcs", targets["foo_objects_0"].Srcs, "lib.c")
	expectList(t, "linkopts", targets["foo"].LinkOpts, "-lm")
	// The library has the name already.
	expectList(t, "deps", targets["foo_program"].Deps, ":foo")
}

func TestBuiltTree_ImportsAndExports(t *testing.T) {
	f := newBuiltTreeFixture(t, "lib.c", "png.h", "build/conf.h", "build/.libs/libpng16.so.16.59.0")
	installRoot := filepath.Join(filepath.Dir(f.root), "install")
	f.write(filepath.Join(installRoot, "usr/include/libpng16/png.h"), "png.h")
	f.write(filepath.Join(installRoot, "usr/include/libpng16/conf.h"), "build/conf.h")
	library := filepath.Join(installRoot, "usr/lib/libpng16.so.16.59.0")
	f.write(library, "")
	if err := os.Symlink(filepath.Base(library), filepath.Join(filepath.Dir(library), "libpng.so")); err != nil {
		t.Fatal(err)
	}
	f.run("build", "gcc -c ../lib.c -fPIC -DPIC -o .libs/lib.o")
	f.run("build", "gcc -shared .libs/lib.o -L/opt/lib -lz -lc -o .libs/libpng16.so.16.59.0")

	tree := f.tree()
	tree.installRoot = installRoot
	if _, err := tree.convert([]byte(f.trace.String())); err == nil || !strings.Contains(err.Error(), `no library "z"`) {
		t.Errorf("want an error for a library that no element provides, got %v", err)
	}

	var err error
	tree.imports, err = manifest.Index(&manifest.Imports{Version: 1, Elements: []*manifest.Element{{
		Name:    "zlib-ng",
		Exports: []*manifest.Export{{CMakeTarget: "zlib-ng::z", BazelLabel: "//elements/zlib-ng:z", LinkLibraries: []string{"z"}}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	targets := f.convert(tree)
	expectList(t, "hdrs", targets["png16"].Hdrs, "build/conf.h", "png.h")
	expectList(t, "includes", targets["png16"].Includes, ".", "build")
	expectList(t, "deps", targets["png16"].Deps, "//elements/zlib-ng:z", ":png16_objects_0")

	pkg, err := tree.convert([]byte(f.trace.String()))
	if err != nil {
		t.Fatal(err)
	}
	exports, err := tree.exports(pkg)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(exports.Elements[0].Exports); n != 1 {
		t.Fatalf("got %d exports, want 1", n)
	}
	export := exports.Elements[0].Exports[0]
	if export.BazelLabel != "//elements/x:png16" {
		t.Errorf("label = %q", export.BazelLabel)
	}
	expectList(t, "names", export.LinkLibraries, "png", "png16")
}

func TestBuiltTree_RefusesWhatItCannotConvert(t *testing.T) {
	for name, commands := range map[string][]string{
		"no command in the trace compiles": {"ar rcs libx.a a.o"},
		"is not part of the tree":          {"gcc -c /elsewhere/a.c -o a.o", "ar rcs libx.a a.o"},
	} {
		f := newBuiltTreeFixture(t, "libx.a")
		for _, command := range commands {
			f.run("", command)
		}
		if _, err := f.tree().convert([]byte(f.trace.String())); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("got error %v, want %q", err, name)
		}
	}
}

func TestIsCompilerDriver(t *testing.T) {
	for bin, want := range map[string]bool{
		"gcc": true, "g++": true, "gcc-13": true, "clang++": true,
		"x86_64-unknown-linux-gnu-gcc": true, "x86_64-linux-gnu-g++-13": true,
		"gcc-ar": false, "cc1": false, "make": false, "ld": false,
	} {
		if got := isCompilerDriver(bin); got != want {
			t.Errorf("isCompilerDriver(%q) = %v", bin, got)
		}
	}
}

func TestLibraryName(t *testing.T) {
	for path, want := range map[string]string{
		"libfoo.a": "foo", ".libs/libpng16.so.16.59.0": "png16", "/lib/libz.so": "z",
		"main.o": "", "foo.source": "",
	} {
		if got := libraryName(path); got != want {
			t.Errorf("libraryName(%q) = %q, want %q", path, got, want)
		}
	}
}
