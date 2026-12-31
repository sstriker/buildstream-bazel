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
	pkg := tree.convert([]byte(f.trace.String()))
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
	expectList(t, "defines of a", a.LocalDefines, "NDEBUG", "X=1")
	expectList(t, "srcs of b", b.Srcs, "arch/b.c")
	expectList(t, "copts of b", b.Copts, "-Ielements/x", "-mavx2")
	expectList(t, "objects", targets["x"].Srcs, ":x_objects_0_files", ":x_objects_1_files")
	if group := targets["x_objects_0_files"].FilegroupOutputGroup; group != "compilation_outputs" {
		t.Errorf("output group = %q", group)
	}
}

func TestBuiltTree_SeveralSourcesAtOnce(t *testing.T) {
	// Lz4 compiles all of its library with a single command.
	f := newBuiltTreeFixture(t, "lib/a.c", "lib/b.c", "lib/libx.a")
	f.run("lib", "gcc -DX=1 -c a.c b.c")
	f.run("lib", "ar rcs libx.a a.o b.o")
	x := f.convert(f.tree())["x_objects_0"]
	expectList(t, "srcs", x.Srcs, "lib/a.c", "lib/b.c")
	expectList(t, "defines", x.LocalDefines, "X=1")
}

func TestBuiltTree_MissingIncludeDirectories(t *testing.T) {
	f := newBuiltTreeFixture(t, "x.c", "x")
	f.run("", "gcc -Werror=missing-include-dirs -Wmissing-include-dirs -Werror=format=2 x.c -o x")
	expectList(t, "copts", f.convert(f.tree())["x"].Copts, "-Werror=format=2")
}

func TestBuiltTree_Sysroot(t *testing.T) {
	f := newBuiltTreeFixture(t, "x.c", "x", "y.c", "y")
	f.run("", "gcc --sysroot=/cross-installation -mshstk x.c -o x")
	f.run("", "gcc --sysroot /cross-installation y.c -o y")
	targets := f.convert(f.tree())
	expectList(t, "copts of x", targets["x"].Copts, "-mshstk")
	expectList(t, "copts of y", targets["y"].Copts)
}

func TestBuiltTree_ForcedFiles(t *testing.T) {
	// Libgcc passes generated files with declarations.
	f := newBuiltTreeFixture(t, "x.c", "x.vis", "x", "y.c", "y")
	f.run("", "gcc -nostdinc -include x.vis x.c -o x")
	f.run("", "gcc --include=x.vis y.c -o y")
	targets := f.convert(f.tree())
	expectList(t, "copts of x", targets["x"].Copts, "-include", "elements/x/x.vis")
	expectList(t, "copts of y", targets["y"].Copts, "-include", "elements/x/x.vis")
	expectList(t, "headers", targets["internal_headers"].TextualHdrs, "x.vis")
}

func TestBuiltTree_CompiledAsCxx(t *testing.T) {
	// GCC does this for one of the files of libgcc that gcov-tool uses.
	f := newBuiltTreeFixture(t, "x.c", "y.cc", "x", "y")
	f.run("", "g++ x.c -o x")
	f.run("", "g++ y.cc -o y")
	targets := f.convert(f.tree())
	expectList(t, "copts of x", targets["x"].Copts, "-x", "c++")
	expectList(t, "copts of y", targets["y"].Copts)
}

func TestBuiltTree_ModulesOfGlibc(t *testing.T) {
	// The library itself can't be converted, as it has code that make
	// generates and passes to the compiler directly.
	f := newBuiltTreeFixture(t, "x.c", "x.so", "libc.so", "elf/ld.so")
	f.run("", "gcc -c -x assembler-with-cpp -o kill.o -")
	f.run("", "gcc -shared -o libc.so kill.o")
	f.run("", "gcc -shared -nostdlib -o x.so x.c libc.so elf/ld.so")
	targets := f.convert(f.tree())
	expectList(t, "srcs", targets["x_objects_0"].Srcs, "x.c")
	expectList(t, "deps", targets["x"].Deps, ":x_objects_0")
}

func TestBuiltTree_LinkedDirectories(t *testing.T) {
	// The headers of alsa-lib include <alsa/x.h>.
	f := newBuiltTreeFixture(t, "x.c", "include/x.h", "x")
	f.write(filepath.Join(f.root, "x.c"), "#include <alsa/x.h>\n")
	for _, name := range []string{"alsa", "unused"} {
		if err := os.Symlink(".", filepath.Join(f.root, "include", name)); err != nil {
			t.Fatal(err)
		}
	}
	f.run("", "gcc -Iinclude x.c -o x")
	f.read("x.c")
	f.read("include/x.h")
	expectList(t, "headers", f.convert(f.tree())["internal_headers"].Hdrs, "include/alsa/x.h", "include/x.h")
}

func TestBuiltTree_WithoutDefaultLibraries(t *testing.T) {
	f := newBuiltTreeFixture(t, "x.c", "x", "y.c", "y")
	f.run("", "gcc -nostdlib x.c -o x -lgcc")
	f.run("", "gcc y.c -o y -lgcc")
	targets := f.convert(f.tree())
	expectList(t, "linkopts of x", targets["x"].LinkOpts, "-lgcc", "-nostdlib")
	expectList(t, "linkopts of y", targets["y"].LinkOpts)
}

func TestBuiltTree_ReplacedPlaceholder(t *testing.T) {
	// Libglycin copies the library that Cargo built over one without code,
	// while the copy of other projects may be a stripped version.
	f := newBuiltTreeFixture(t, "libx.so", "y.c", "liby.so")
	f.run("", "gcc -shared -o libx.so /usr/lib/libm.so")
	f.run("", "cp -a target/release/libx.so libx.so")
	f.run("", "gcc -shared -o liby.so y.c")
	f.run("", "strip -o liby.tmp liby.so")
	f.run("", "mv liby.tmp liby.so")
	tree := f.tree()
	targets := f.convert(tree)
	if _, ok := targets["x"]; ok || len(tree.refused) != 1 || tree.refused[0].Output != "libx.so" {
		t.Errorf("got refusals %v", tree.refused)
	}
	expectList(t, "srcs", targets["y_objects_0"].Srcs, "y.c")
}

func TestBuiltTree_LinkerOptions(t *testing.T) {
	f := newBuiltTreeFixture(t, "x.c", "x", "y.c", "liby.so")
	f.run("", "gcc x.c -o x -Wl,--as-needed -Wl,--wrap=malloc -Wl,-z,now,-wrap,free,-E -Wl,--defsym=a=b -Wl,--gc-sections")
	f.run("", "gcc -shared y.c -o liby.so -Wl,--wrap=malloc")
	targets := f.convert(f.tree())
	expectList(t, "linkopts of x", targets["x"].LinkOpts,
		"-Wl,--defsym=a=b", "-Wl,--gc-sections", "-Wl,--wrap=free", "-Wl,--wrap=malloc", "-rdynamic")
	expectList(t, "copts of x", targets["x"].Copts)
	// Would apply to everything that uses it.
	expectList(t, "linkopts of y", targets["y"].LinkOpts)
}

func TestBuiltTree_ForcedHeaderOfCompiler(t *testing.T) {
	f := newBuiltTreeFixture(t, "math/x.S", "math/own.h", "x")
	f.run("math", "gcc -include cet.h -include own.h x.S -o ../x")
	targets := f.convert(f.tree())
	expectList(t, "copts of x", targets["x"].Copts, "-include", "cet.h", "-include", "elements/x/math/own.h")
}

func TestBuiltTree_ObjectsOfOtherCompilers(t *testing.T) {
	f := newBuiltTreeFixture(t, "x.c", "y.asm", "y.obj", "libx.so")
	f.run("", "nasm -f elf64 y.asm -o y.obj")
	f.run("", "gcc -shared -o libx.so x.c y.obj")
	tree := f.tree()
	if targets := f.convert(tree); len(targets) != 0 {
		t.Errorf("got targets %v", targets)
	}
	if len(tree.refused) != 1 || !strings.Contains(tree.refused[0].Reason, "y.obj") {
		t.Errorf("got refusals %v", tree.refused)
	}
}

func TestBuiltTree_SpecFile(t *testing.T) {
	f := newBuiltTreeFixture(t, "x.c", "src/gcc.specs", "x")
	f.run("", "gcc -specs="+f.root+"/src/gcc.specs -specs=nano.specs x.c -o x")
	targets := f.convert(f.tree())
	expectList(t, "copts", targets["x"].Copts, "-specs=elements/x/src/gcc.specs", "-specs=nano.specs")
	expectList(t, "files", targets["internal_headers"].TextualHdrs, "src/gcc.specs")
}

func TestBuiltTree_EmbeddedFiles(t *testing.T) {
	f := newBuiltTreeFixture(t, "lib/x.S", "lib/x.efi", "x", "lib/y.S", "lib/program", "y")
	f.write(filepath.Join(f.root, "lib/x.S"), "\t.incbin \"lib/x.efi\"\n#ifdef OTHER\n.incbin \"none\"\n#endif\n")
	f.write(filepath.Join(f.root, "lib/y.S"), ".incbin \"lib/program\"\n")
	f.write(filepath.Join(f.root, "lib/program"), "")
	f.run("", "gcc lib/x.S -o x")
	f.run("", "gcc lib/y.S -o y")
	tree := f.tree()
	targets := f.convert(tree)
	expectList(t, "copts", targets["x"].Copts, "-Ielements/x")
	expectList(t, "files", targets["internal_headers"].TextualHdrs, "lib/x.efi")
	if _, ok := targets["y"]; ok || len(tree.refused) != 1 || !strings.Contains(tree.refused[0].Reason, "embeds lib/program") {
		t.Errorf("got refusals %v", tree.refused)
	}
}

func TestBuiltTree_CombinedObjects(t *testing.T) {
	f := newBuiltTreeFixture(t, "a.c", "b.c", "c.c", "start.o", "x")
	for _, name := range []string{"a", "b", "c"} {
		f.run("", "gcc -c "+name+".c")
	}
	f.run("", "gcc -nostdlib -r -o start.o a.o b.o")
	f.run("", "gcc -o x c.o start.o")
	tree := f.tree()
	targets := f.convert(tree)
	expectList(t, "srcs", targets["x"].Srcs, "a.c", "b.c", "c.c")
	if len(targets) != 1 || len(tree.refused) != 1 || tree.refused[0].Output != "start.o" {
		t.Errorf("got targets %v and refusals %v", targets, tree.refused)
	}
}

func TestBuiltTree_WithoutLibc(t *testing.T) {
	f := newBuiltTreeFixture(t, "x.c", "x", "y.c", "liby.a")
	f.run("", "gcc x.c -o x")
	f.run("", "gcc -c y.c")
	f.run("", "ar cr liby.a y.o")
	tree := f.tree()
	tree.environment.WithoutLibc = true
	targets := f.convert(tree)
	if _, ok := targets["y"]; !ok || len(tree.refused) != 1 || tree.refused[0].Output != "x" {
		t.Errorf("got targets %v and refusals %v", targets, tree.refused)
	}
}

func TestBuiltTree_PrecompiledHeaders(t *testing.T) {
	// Like Meson does it: the precompiled header is found through -I.
	f := newBuiltTreeFixture(t, "a.c", "tools/precompiled.h", "config.h", "build/tool")
	f.run("build", "gcc -Itool.p -I.. -c ../tools/precompiled.h -o tool.p/precompiled.h.gch")
	f.run("build", "gcc -Itool.p -I.. -fpch-preprocess -include precompiled.h -include config.h -c ../a.c -o tool.p/a.c.o")
	f.run("build", "gcc -o tool tool.p/a.c.o")
	targets := f.convert(f.tree())
	expectList(t, "copts", targets["tool"].Copts, "-Ielements/x",
		"-include", "elements/x/tools/precompiled.h", "-include", "elements/x/config.h")
}

func TestBuiltTree_DefinedHeaderPaths(t *testing.T) {
	// Git includes this one through a macro. Other paths may be anything.
	f := newBuiltTreeFixture(t, "a.c", "version.h", "tool")
	f.run("", fmt.Sprintf(`gcc -I. -DVERSION_H="%s/version.h" -DSRCDIR="%s" -o tool a.c`, f.root, f.root))
	targets := f.convert(f.tree())
	expectList(t, "defines", targets["tool"].LocalDefines,
		fmt.Sprintf("SRCDIR=%q", f.root), `VERSION_H="version.h"`)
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

func TestBuiltTree_IncludedSources(t *testing.T) {
	f := newBuiltTreeFixture(t, "b.c", "names.list", "notes.txt", "tool")
	f.write(filepath.Join(f.root, "sub/names.list"), "")
	f.write(filepath.Join(f.root, "a.c"), "#include <stdio.h>\n # include \"sub/b.c\"\n#define NAMES \"names.list\"\n#include NAMES\n")
	f.run("", "gcc -o tool a.c b.c")
	for _, name := range []string{"a.c", "b.c", "names.list", "notes.txt", "sub/names.list"} {
		f.read(name)
	}
	targets := f.convert(f.tree())
	expectList(t, "srcs", targets["tool"].Srcs, "a.c", "b.c")
	expectList(t, "textual headers", targets["internal_headers"].TextualHdrs, "b.c", "names.list")
}

// Code may be in files with any extension, which include others in turn.
func TestBuiltTree_IncludedSourcesOfIncludedSources(t *testing.T) {
	f := newBuiltTreeFixture(t, "z.ch", "notes.txt", "unused.ch", "tool")
	f.write(filepath.Join(f.root, "a.c"), "#include \"c.ch\"\n")
	f.write(filepath.Join(f.root, "c.ch"), "#include \"b.ch\"\n")
	f.write(filepath.Join(f.root, "b.ch"), "#  define FILE     \"z.ch\"\n#include FILE\n")
	f.write(filepath.Join(f.root, "other.txt"), "#include \"unused.ch\"\n")
	f.run("", "gcc -o tool a.c")
	for _, name := range []string{"a.c", "b.ch", "c.ch", "notes.txt", "other.txt", "unused.ch", "z.ch"} {
		f.read(name)
	}
	targets := f.convert(f.tree())
	expectList(t, "textual headers", targets["internal_headers"].TextualHdrs, "b.ch", "c.ch", "z.ch")
}

func TestBuiltTree_ExplicitStartupObjects(t *testing.T) {
	// Libtool's names of directories can't be part of those of targets.
	f := newBuiltTreeFixture(t, "a.cc", "b.cc", ".libs/libx.so.1", "b/.libs/libx.so.1")
	f.run("", "g++ -c a.cc")
	f.run("", "g++ -c b.cc")
	f.run("", "g++ -shared -nostdlib /usr/lib/crti.o /usr/lib/gcc/crtbeginS.o a.o -lstdc++ -lc /usr/lib/gcc/crtendS.o /usr/lib/crtn.o -o .libs/libx.so.1")
	f.run("b", "g++ -shared ../b.o -o .libs/libx.so.1")
	targets := f.convert(f.tree())
	expectList(t, "srcs", targets["x_objects_0"].Srcs, "a.cc")
	expectList(t, "srcs", targets["b_x_objects_0"].Srcs, "b.cc")
	// The compiler adds these by itself.
	expectList(t, "linkopts", targets["b_x"].LinkOpts, "-lm", "-lstdc++")
	for name, target := range targets {
		if slices.Contains(target.LinkOpts, "-nostdlib") {
			t.Errorf("%s has -nostdlib", name)
		}
	}
}

func TestBuiltTree_SharedLibraryOfArchive(t *testing.T) {
	// Only the command that creates the shared library, which has no objects,
	// tells what the static one depends on.
	f := newBuiltTreeFixture(t, "x.c", "y.c", "main.c", "libx.a", "libx_pic.a", "libx.so", "liby.a", "tool")
	f.run("", "gcc -c x.c")
	f.run("", "gcc -fPIC -c x.c -o x.os")
	f.run("", "gcc -c y.c")
	f.run("", "gcc -c main.c")
	f.run("", "ar cr libx.a x.o")
	f.run("", "ar cr libx_pic.a x.os")
	f.run("", "ar cr liby.a y.o")
	f.run("", "gcc -shared -o libx.so -Wl,--whole-archive libx_pic.a -Wl,--no-whole-archive liby.a -lm")
	f.run("", "gcc -o tool main.o libx.so")
	tree := f.tree()
	targets := f.convert(tree)
	if len(tree.refused) != 0 {
		t.Fatalf("got refusals %v", tree.refused)
	}
	expectList(t, "linkopts", targets["x"].LinkOpts, "-lm")
	if deps := targets["x"].Deps; !slices.Contains(deps, ":y") || slices.Contains(deps, ":x_pic") {
		t.Errorf("deps = %q", deps)
	}
}

func TestBuiltTree_SharedObjectNames(t *testing.T) {
	// Readline names objects .so, and Binutils has libraries whose names
	// include a version that programs don't use.
	f := newBuiltTreeFixture(t, "x.c", "main.c", "other.c", "libx-2.so", "tool", "named", ".libs/conftest")
	if err := os.Symlink("libx-2.so", filepath.Join(f.root, "libx.so")); err != nil {
		t.Fatal(err)
	}
	f.run("", "gcc -fPIC -c x.c -o x.o")
	f.run("", "mv x.o x.so")
	f.run("", "gcc -shared -o libx-2.so x.so")
	f.run("", "gcc -o .libs/conftest conftest.c")
	f.run("", "gcc -o tool main.c libx.so")
	f.run("", "gcc -o named other.c -L. -lx")
	tree := f.tree()
	targets := f.convert(tree)
	if len(tree.refused) != 0 {
		t.Fatalf("got refusals %v", tree.refused)
	}
	expectList(t, "srcs", targets["x-2_objects_0"].Srcs, "x.c")
	expectList(t, "deps", targets["tool"].Deps, ":x-2")
	expectList(t, "deps", targets["named"].Deps, ":x-2")
}

func TestBuiltTree_SharedObjects(t *testing.T) {
	// The programs of git have most objects in common, and a library of
	// elfutils has those of another one, which it depends on.
	f := newBuiltTreeFixture(t, "common.c", "main.c", "a.c", "b.c", "x.c", "y.c", "a", "b", "c", "libx.a", "liby.so")
	for _, name := range []string{"common", "main", "a", "b", "x", "y"} {
		f.run("", "gcc -DN=1 -c "+name+".c")
	}
	f.run("", "ar cr libx.a x.o")
	f.run("", "gcc -shared -o liby.so y.o x.o -L. -lx -lm")
	f.run("", "gcc -o a a.o main.o common.o -lm")
	f.run("", "gcc -o b b.o main.o common.o liby.so")
	f.run("", "gcc -o c main.o common.o")
	tree := f.tree()
	targets := f.convert(tree)
	if len(tree.refused) != 0 {
		t.Fatalf("got refusals %v", tree.refused)
	}
	shared := targets["a_objects_1"]
	expectList(t, "shared srcs", shared.Srcs, "common.c", "main.c")
	if !shared.Alwayslink {
		t.Error("shared objects may be left out")
	}
	expectList(t, "srcs of a", targets["a"].Srcs, "a.c")
	expectList(t, "deps of a", targets["a"].Deps, ":a_objects_1")
	expectList(t, "srcs of b", targets["b"].Srcs, "b.c")
	expectList(t, "deps of b", targets["b"].Deps, ":y", ":a_objects_1")
	expectList(t, "srcs of c", targets["c"].Srcs)
	expectList(t, "deps of c", targets["c"].Deps, ":a_objects_1")
	expectList(t, "srcs of x", targets["x"].Srcs, ":x_objects_0_files")
	expectList(t, "srcs of y", targets["y"].Srcs, ":y_objects_0_files", ":x_objects_0_files")
	expectList(t, "deps of shared", targets["x_objects_0"].ImplementationDeps)
	if n := len(targets); n != 10 {
		t.Errorf("got %d targets", n)
	}
}

func TestUseLocalIncludes(t *testing.T) {
	tree := &builtTree{packagePath: "external/x"}
	pkg := &ir.Package{Targets: []ir.Target{{Copts: []string{
		"-Iexternal/x/b", "-I$(BINDIR)/external/x/b", "-Iexternal/x", "-Iexternal/xy/include", "-Iexternal/x/a", "-O2",
	}}}}
	tree.useLocalIncludes(pkg)
	expectList(t, "local_includes", pkg.Targets[0].LocalIncludes, "b", ".")
	expectList(t, "copts", pkg.Targets[0].Copts, "-Iexternal/xy/include", "-Iexternal/x/a", "-O2")
}

func TestBuiltTree_ParentOfIncludeDirectory(t *testing.T) {
	// Libassuan's tests include a generated header through a directory that
	// does not have any itself.
	f := newBuiltTreeFixture(t, "tests/t.c", "build/src/x.h", "build/tests/t")
	f.write(filepath.Join(f.root, "tests/t.c"), "#include \"../src/x.h\"\n")
	f.run("build/tests", "gcc -I. -I.. -o t ../../tests/t.c")
	f.read("tests/t.c")
	f.read("build/src/x.h")
	targets := f.convert(f.tree())
	expectList(t, "headers", targets["internal_headers"].Hdrs, "build/src/x.h", "build/tests/directory_exists.h")
}

func TestBuiltTree_CombinedArchives(t *testing.T) {
	// Libtool extracts static libraries to add them to another one.
	f := newBuiltTreeFixture(t, "a.c", "b.c", "c.c", "main.c", "tool")
	f.run("", "gcc -c a.c")
	f.run("", "gcc -c b.c")
	f.run("", "gcc -c c.c")
	f.run("", "gcc -c main.c")
	f.run("", "ar cr libold.a c.o")
	f.run("", "rm -f libold.a")
	f.run("", "ar cr libold.a a.o")
	f.run("", "ar q libold.a b.o")
	f.run("lib.lax/libold.a", "ar x ../../libold.a")
	f.run("", "gcc -o tool main.o lib.lax/libold.a/a.o lib.lax/libold.a/b.o")
	expectList(t, "srcs", f.convert(f.tree())["tool"].Srcs, "a.c", "b.c", "main.c")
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
	f.run("build", "gcc -c ../lib.c -fPIC -DPIC -I/usr/include -I/usr/include/lcms2 -o .libs/lib.o")
	f.run("build", "gcc -shared .libs/lib.o -L/opt/lib -lz -lc -o .libs/libpng16.so.16.59.0")

	tree := f.tree()
	if targets := f.convert(tree); len(targets) != 0 || len(tree.refused) != 1 || !strings.Contains(tree.refused[0].Reason, `no library "z"`) {
		t.Errorf("want a refusal for a library that no element provides, got %v", tree.refused)
	}

	var err error
	tree.imports, err = manifest.Index(&manifest.Imports{Version: 1, Elements: []*manifest.Element{{
		Name:    "zlib-ng",
		Exports: []*manifest.Export{{CMakeTarget: "zlib-ng::z", BazelLabel: "//elements/zlib-ng:z", LinkLibraries: []string{"z"}}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	tree.environment = buildEnvironment{
		Installed: map[string]string{
			"usr/lib/libpng16.so.16.59.0": "",
			"usr/lib/libpng16.so.16":      "libpng16.so.16.59.0",
			"usr/lib/libpng.so":           "/usr/lib/libpng16.so.16",
		},
		PublicHeaders: ":installed_headers",
		Headers: []headerGroup{{
			Label: "//elements/lcms:installed_headers",
			Root:  "elements/lcms/installed",
			Files: map[string]string{"/usr/include/lcms2/lcms2.h": "usr/include/lcms2/lcms2.h"},
		}},
	}
	targets := f.convert(tree)
	expectList(t, "copts", targets["png16_objects_0"].Copts, "-Ielements/lcms/installed/usr/include/lcms2")
	expectList(t, "deps of objects", targets["png16_objects_0"].ImplementationDeps, "//elements/lcms:installed_headers", "//elements/zlib-ng:z")
	expectList(t, "deps", targets["png16"].Deps, "//elements/zlib-ng:z", ":installed_headers", ":png16_objects_0")

	exports := tree.exports(tree.convert([]byte(f.trace.String())))
	if n := len(exports.Elements[0].Exports); n != 1 {
		t.Fatalf("got %d exports, want 1", n)
	}
	export := exports.Elements[0].Exports[0]
	if export.BazelLabel != "//elements/x:png16" {
		t.Errorf("label = %q", export.BazelLabel)
	}
	expectList(t, "names", export.LinkLibraries, "png", "png16")
}

func TestBuiltTree_ToolchainCopts(t *testing.T) {
	// Files that aren't compiled with all options that the toolchain
	// provides disable these.
	f := newBuiltTreeFixture(t, "a.c", "b.c", "libx.a")
	f.run("", "gcc -O2 -g -fexceptions -O3 -c a.c")
	f.run("", "gcc -O2 -g -c b.c")
	f.run("", "ar rcs libx.a a.o b.o")
	tree := f.tree()
	tree.environment.ToolchainCopts = []string{"-O2", "-g", "-fexceptions"}
	targets := f.convert(tree)
	a, b := targets["x_objects_0"], targets["x_objects_1"]
	expectList(t, "copts of a", a.Copts, "-O3")
	expectList(t, "features of a", a.Features)
	expectList(t, "copts of b", b.Copts, "-O2", "-g")
	expectList(t, "features of b", b.Features, "-element_copts")
}

func TestBuiltTree_MovedTree(t *testing.T) {
	f := newBuiltTreeFixture(t, "a.c", "a")
	f.trace.WriteString(`cwd:"/build"  execve("/usr/bin/gcc", ["gcc", "a.c", "-I/build", "-o", "a"], 0x0) = 0` + "\n")
	tree := f.tree()
	tree.environment.SourceRoot = "/build"
	targets := f.convert(tree)
	expectList(t, "srcs", targets["a"].Srcs, "a.c")
	expectList(t, "copts", targets["a"].Copts, "-Ielements/x")
}

func TestBuiltTree_ProgramsWithEqualNames(t *testing.T) {
	f := newBuiltTreeFixture(t, "a/main.c", "a/main", "b/main.c", "b/main")
	f.run("a", "gcc main.c -o main")
	f.run("b", "gcc main.c -o main")
	targets := f.convert(f.tree())
	expectList(t, "srcs", targets["main"].Srcs, "a/main.c")
	expectList(t, "srcs", targets["b_main"].Srcs, "b/main.c")
}

func TestBuiltTree_LibrariesWithEqualNames(t *testing.T) {
	// Gettext has two copies of libxml. The order of a parallel build differs.
	for _, dirs := range [][]string{{"a", "b"}, {"b", "a"}} {
		f := newBuiltTreeFixture(t, "a/x.c", "a/libx.a", "b/x.c", "b/libx.a", "main.c", "main")
		for _, dir := range dirs {
			f.run(dir, "gcc -c x.c -o x.o")
			f.run(dir, "ar cr libx.a x.o")
		}
		f.run("", "gcc main.c -o main b/libx.a")
		targets := f.convert(f.tree())
		expectList(t, "srcs", targets["x_objects_0"].Srcs, "a/x.c")
		expectList(t, "srcs", targets["b_x_objects_0"].Srcs, "b/x.c")
		if deps := targets["main"].Deps; !slices.Contains(deps, ":b_x") || slices.Contains(deps, ":x") {
			t.Errorf("deps = %q", deps)
		}
	}
}

func TestBuiltTree_NamesOfDirectoriesWithDashes(t *testing.T) {
	// Ruby has such a directory. Names of targets can't start that way.
	f := newBuiltTreeFixture(t, "a/x.c", "a/x", "b/-test-/x.c", "b/-test-/x")
	f.run("a", "gcc x.c -o x")
	f.run("b/-test-", "gcc x.c -o x")
	targets := f.convert(f.tree())
	expectList(t, "srcs", targets["x"].Srcs, "a/x.c")
	expectList(t, "srcs", targets["_test-_x"].Srcs, "b/-test-/x.c")
}

func TestBuiltTree_RefusesWhatItCannotConvert(t *testing.T) {
	for reason, commands := range map[string][]string{
		"no command in the trace compiles": {"ar rcs libx.a a.o"},
		"is not part of the tree":          {"gcc -c /elsewhere/a.c -o a.o", "ar rcs libx.a a.o"},
	} {
		f := newBuiltTreeFixture(t, "libx.a", "main.c", "main", "other")
		for _, command := range commands {
			f.run("", command)
		}
		f.run("", "gcc main.c libx.a -o main")
		f.run("", "gcc main.c -o other")
		tree := f.tree()
		targets := f.convert(tree)
		if len(targets) != 1 || targets["other"].Name == "" {
			t.Errorf("want only the target that has nothing to do with the library, got %v", targets)
		}
		if len(tree.refused) != 2 || !strings.Contains(tree.refused[0].Reason, reason) || tree.refused[1].Reason != "depends on x" {
			t.Errorf("got refusals %v, want %q", tree.refused, reason)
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
