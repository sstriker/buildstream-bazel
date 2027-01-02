package main

import (
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/units"
	"github.com/sstriker/buildstream-bazel/internal/testtree"
)

func expectList(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s = %q, want %q", what, got, want)
	}
}

func TestParseCompilation(t *testing.T) {
	c := parseCompilation(strings.Fields(
		"-quiet -I include -I . -D X=1 -MD a.d -MF .deps/a.d -MT a.o ../a.c -include config.h -dumpbase a.c -O2 -o /tmp/a.s"),
		driverOptions("'-c' '-DX='\\''1'\\''' '-m32'"))
	if c.source != "../a.c" || c.args[c.output] != "/tmp/a.s" {
		t.Errorf("source = %q, output = %q", c.source, c.args[c.output])
	}
	expectList(t, "dependencies", c.dependencies, ".deps/a.d")
	expectList(t, "targets", c.targets, "a.o")
	expectList(t, "forced", c.forced, "config.h")
	expectList(t, "directories", c.search.explicit(), "include", ".")
	expectList(t, "driver options", c.driver, "-c", "-DX='1'", "-m32")
	if !c.hasDriverOption("-m64", "-m32") || c.hasDriverOption("-E") {
		t.Error("unexpected driver options")
	}
}

func TestIncludedNames(t *testing.T) {
	var got []string
	for _, n := range includedNames([]byte("#include <a.h>\n # \tinclude\t\"b.h\" // c\n#if 0\n#include_next <c.h>\n#endif\nint include;\n#define X\n")) {
		got = append(got, n.name)
	}
	expectList(t, "names", got, "a.h", "b.h", "c.h")
}

func TestSplitArguments(t *testing.T) {
	expectList(t, "arguments", splitArguments("-o a\\ b\n\"c d\" 'e\"f' ''\t-lg "), "-o", "a b", "c d", `e"f`, "", "-lg")
}

func TestParents(t *testing.T) {
	expectList(t, "parents", parents("/src/build", "../lib/../include"), "/src/build", "/src/lib")
	expectList(t, "parents of an absolute path", parents("/src", "/a/b/../c"), "/a/b")
	expectList(t, "parents of a name", parents("/src", "a/b.h"))
}

func TestBuildTool(t *testing.T) {
	for _, test := range []struct {
		ancestors     []string
		tool, libtool bool
	}{
		{[]string{"gcc -c a.c", "/bin/sh -c gcc", "make -j4", "sh"}, true, false},
		{[]string{"gcc -c a.c", "/bin/bash ../libtool --mode=compile gcc", "/usr/bin/make"}, true, true},
		{[]string{"gcc -c a.c", "/bin/sh ./configure --prefix=/usr", "sh"}, false, false},
		// Of a subdirectory, by way of a rule.
		{[]string{"gcc -c a.c", "/bin/sh ./configure", "make"}, false, false},
		{[]string{"gcc -c a.c", "/bin/sh ./config.status --recheck", "make"}, false, false},
		{[]string{"gcc a.c", "perl Configure", "sh"}, false, false},
		{[]string{"gcc -c a.c", "python3 -P /usr/lib/python3/pyproject_hooks/_in_process/_in_process.py build_wheel /tmp/x"}, true, false},
		{[]string{"gcc -c a.c", "ninja cmTC_1", "cmake -B build", "sh"}, false, false},
		{[]string{"gcc -c a.c", "make -f b.make", "make cmTC_1/fast", "cmake -S. -Bbuild", "sh -c cmake -S.", "ninja"}, false, false},
		{[]string{"gcc -c a.c", "sh -c gcc", "ninja", "cmake --build build", "sh"}, true, false},
		{[]string{"gcc -c a.c", "make", "sh -c make", "cmake -P external.cmake", "ninja"}, true, false},
		// This only mentions it.
		{[]string{"gcc -c a.c", "sh -c cd x && gcc -c a.c # configure", "ninja"}, true, false},
	} {
		var ancestors [][]string
		for _, command := range test.ancestors {
			ancestors = append(ancestors, strings.Fields(command))
		}
		if tool, libtool := buildTool(ancestors); tool != test.tool || libtool != test.libtool {
			t.Errorf("buildTool(%q) = %v, %v", test.ancestors, tool, libtool)
		}
	}
}

// project is one that gets built with this program instead of a compiler.
type project struct {
	t               *testing.T
	root, directory string
}

func newProject(t *testing.T, files map[string]string) *project {
	t.Helper()
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("only supports Linux on x86-64")
	}
	for _, name := range []string{"gcc", "g++", "make", "ar"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skip(err)
		}
	}
	// The path becomes the interpreter of programs, the length of which has a limit.
	directory, err := os.MkdirTemp("", "stand-in")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(directory) })
	p := &project{t: t, root: filepath.Join(directory, "src"), directory: directory}
	build := exec.Command("go", "build", "-o", filepath.Join(directory, "stand-in"), ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	for _, name := range []string{"bin", "state", "state/libraries"} {
		if err := os.Mkdir(filepath.Join(directory, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"cc1", "cc1plus", "collect2", libraryCreator} {
		if err := os.Symlink("../stand-in", filepath.Join(directory, "bin", name)); err != nil {
			t.Fatal(err)
		}
	}
	p.write("../root", p.root)
	for name, body := range files {
		p.write(name, body)
	}
	return p
}

func (p *project) write(name, body string) {
	p.t.Helper()
	path := filepath.Join(p.root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		p.t.Fatal(err)
	}
}

func (p *project) read(name string) string {
	data, err := os.ReadFile(filepath.Join(p.root, name))
	if err != nil {
		return ""
	}
	return string(data)
}

func (p *project) run(name string, args ...string) (string, error) {
	command := exec.Command(name, args...)
	command.Dir = p.root
	command.Env = append(os.Environ(), "COMPILER_PATH="+filepath.Join(p.directory, "bin"), "MAKEFLAGS=")
	output, err := command.CombinedOutput()
	return string(output), err
}

func (p *project) isPlaceholder(name string) bool {
	return units.Markers.MatchString(p.read(name))
}

var sources = map[string]string{
	"Makefile": `
all: main libx.so
gen: gen.c libtable.a
	gcc -o $@ gen.c -L. -ltable
libtable.a: table.cc
	g++ -c table.cc
	ar rcs $@ table.o
out.h: gen
	./gen > $@
main.o: main.c out.h
	gcc -MD -c main.c
main: main.o libx.so
	gcc -o $@ main.o -L. -lx
libx.so: x.c
	gcc -shared -fPIC -Wl,-soname,libx.so.1 -o $@ x.c
`,
	"gen.c":    "#include <stdio.h>\nint value(void);\nint main(void) { printf(\"#define VALUE %d\\n\", value()); }\n",
	"table.cc": "extern \"C\" int value() { return 42; }\n",
	"main.c":   "#include \"out.h\"\n#ifdef NEVER\n#include \"other.h\"\n#endif\nint main(void) { return this_is_not_defined; }\n",
	"other.h":  "",
	"x.c":      "This is not C.\n",
}

func TestBuild(t *testing.T) {
	p := newProject(t, sources)
	if output, err := p.run("make"); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	// The build runs the program, so it consists of actual code.
	if got := p.read("out.h"); got != "#define VALUE 42\n" {
		t.Errorf("out.h = %q", got)
	}
	// It still tells which recipe it is, for if the build installs it.
	if !p.isPlaceholder("gen") || !strings.Contains(p.read("gen"), "#define VALUE") {
		t.Error("gen isn't the actual program, or lacks its marker")
	}
	// Neither of these could have been compiled.
	for _, name := range []string{"main.o", "main", "libx.so"} {
		if !p.isPlaceholder(name) {
			t.Errorf("%s is not a placeholder", name)
		}
	}
	for _, name := range []string{"main.c", "out.h", "other.h"} {
		if !strings.Contains(p.read("main.d"), name) {
			t.Errorf("main.d lacks %s: %s", name, p.read("main.d"))
		}
	}
	if output, err := p.run("strip", "main", "libx.so"); err != nil || !p.isPlaceholder("main") || !p.isPlaceholder("libx.so") {
		t.Errorf("strip: %v: %s", err, output)
	}
}

func TestNarrowedSources(t *testing.T) {
	p := newProject(t, sources)
	p.write("../narrowed", "table.cc\ngen.c\nmain.c\nx.c\ndata.txt\n")
	p.write("Makefile", strings.Replace(sources["Makefile"], "./gen >", "./gen data.txt >", 1))
	p.write("data.txt", "")
	for _, name := range []string{"table.cc", "main.c", "x.c"} {
		p.write(name, "")
	}
	p.write("gen.c", "#include <stdio.h>\n")
	if output, err := p.run("make"); err == nil {
		t.Fatalf("this can't have run gen: %s", output)
	}
	// All that the program consists of and its arguments, but nothing else.
	needed := strings.Fields(p.read("../state/needed_sources"))
	slices.Sort(needed)
	expectList(t, "needed sources", slices.Compact(needed), "data.txt", "gen.c", "table.cc")
}

func TestMissingLibrary(t *testing.T) {
	p := newProject(t, map[string]string{"Makefile": "x:\n\tgcc -o x x.c -ldoes-not-exist\n", "x.c": "int main(void) { return 0; }\n"})
	if output, err := p.run("make"); err == nil || !strings.Contains(output, "does-not-exist") {
		t.Errorf("make: %v: %s", err, output)
	}
}

func TestLoadedLibrary(t *testing.T) {
	p := newProject(t, map[string]string{
		"Makefile": "x.txt: x libx.so\n\t./x > $@\nlibx.so: y.c\n\tgcc -shared -o $@ y.c\nx: x.c\n\tgcc -o $@ x.c -ldl\n",
		"x.c":      "#include <dlfcn.h>\n#include <stdio.h>\nint main(void) { return !dlopen(\"./libx.so\", RTLD_NOW); }\n",
		"y.c":      "int y;\n",
	})
	if output, err := p.run("make"); err == nil {
		t.Errorf("a placeholder got loaded: %s", output)
	}
	// It tells what to create, which build-tracer has happen as the program opens that.
	path := regexp.MustCompile(regexp.QuoteMeta(p.directory) + "/state/libraries/[0-9a-f]+").FindString(p.read("libx.so"))
	if output, err := p.run(filepath.Join(p.directory, "bin", libraryCreator), path); path == "" || err != nil {
		t.Fatalf("%q: %v: %s", path, err, output)
	}
	if output, err := p.run("./x"); err != nil {
		t.Errorf("%v: %s", err, output)
	}
}

// TestRunpath runs a program that has to search a directory for libraries.
func TestRunpath(t *testing.T) {
	p := newProject(t, map[string]string{
		"Makefile": "x.txt: x\n\t./x > $@\nx: x.c lib/liby.so\n\tgcc -o $@ x.c -Llib -ly -Wl,-rpath,'$$ORIGIN/lib'\nlib/liby.so: y.c\n\tmkdir -p lib\n\tgcc -shared -o $@ y.c\n",
		"x.c":      "#include <stdio.h>\nint y(void);\nint main(void) { return printf(\"%d\", y()) < 0; }\n",
		"y.c":      "int y(void) { return 7; }\n",
	})
	if output, err := p.run("make"); err != nil || p.read("x.txt") != "7" {
		t.Errorf("make: %v: %s", err, output)
	}
}

func TestCheck(t *testing.T) {
	// A script that isn't run by a build tool wants to know whether this works.
	p := newProject(t, map[string]string{"x.c": "int main(void) { return y; }\n"})
	if output, err := p.run("sh", "-c", "gcc -c x.c; exit $?"); err == nil {
		t.Errorf("this can't be compiled: %s", output)
	}
}

// TestOwnCompiler builds a compiler, and then a file with that.
func mustRecipe(t *testing.T, p *project, name string) string {
	t.Helper()
	result, err := recipeOf(filepath.Join(p.root, name))
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// TestSameRecipe compiles and links in another order than before, like a parallel build may: a
// header that a file could include is there or not yet, and make sets another language.
func TestSameRecipe(t *testing.T) {
	p := newProject(t, map[string]string{
		"x.c":      "#if 0\n#include <late.h>\n#endif\nint main(void) { return 0; }\n",
		"Makefile": "x: x.o\n\tLC_ALL=$(LANGUAGE) gcc -o $@ $^\nx.o: x.c\n\tgcc -Iinclude -c x.c\n",
	})
	var objects, programs []string
	for _, language := range []string{"C", "C.UTF-8"} {
		if output, err := p.run("sh", "-c", "rm -f x x.o; make x LANGUAGE="+language); err != nil {
			t.Fatalf("%v: %s", err, output)
		}
		objects = append(objects, mustRecipe(t, p, "x.o"))
		programs = append(programs, mustRecipe(t, p, "x"))
		p.write("include/late.h", "")
	}
	if objects[0] != objects[1] {
		t.Error("the recipe of the object depends on which headers exist")
	}
	if programs[0] != programs[1] {
		t.Error("the recipe of the program depends on the language")
	}
	// What gets compiled still has the header, in case that is needed.
	lists := strings.Fields(p.read("../state/" + units.Included + "/" + objects[0]))
	if len(lists) != 2 || !strings.Contains(p.read("../state/headers/"+lists[1]), "/include/late.h") {
		t.Errorf("the lists of headers are %q", lists)
	}
}

// TestModules has code that imports modules, and a program of the build that consists of these.
func TestModules(t *testing.T) {
	p := newProject(t, map[string]string{
		"one.cc":  "export module one;\nexport int one() { return 1; }\n",
		"two.cc":  "export module two;\nexport import one;\nexport int two() { return one() + 1; }\n",
		"main.cc": "import two;\nint main() { return two() + one() - 3; }\n",
		"Makefile": "all: main\n\t./main && echo ran > result\nmain: one.o two.o main.o\n\tg++ -o $@ $^\n" +
			"%.o: %.cc\n\tg++ -fmodules-ts -c $<\ntwo.o: one.o\nmain.o: two.o\n",
	})
	if output, err := p.run("make", "main"); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	r, err := newStandIn(p.directory).load(mustRecipe(t, p, "main.o"))
	if err != nil {
		t.Fatal(err)
	}
	expectList(t, "modules", r.Modules, mustRecipe(t, p, "one.o"), mustRecipe(t, p, "two.o"))
	if _, err := os.Stat(filepath.Join(p.root, "gcm.cache")); err == nil {
		t.Error("it compiled a module that nothing needs yet")
	}
	if output, err := p.run("make"); err != nil || p.read("result") == "" {
		t.Errorf("%v: %s", err, output)
	}
}

// TestLinkedSource compiles a source without contents by a link that a configure script created.
func TestLinkedSource(t *testing.T) {
	p := newProject(t, map[string]string{"source/x.c": "\n", "Makefile": "all: x\n\t./x\nx: build/x.c\n\tgcc -o $@ $^\n"})
	p.write("../narrowed", "source/x.c")
	if err := errors.Join(os.Mkdir(filepath.Join(p.root, "build"), 0o755), os.Symlink("../source/x.c", filepath.Join(p.root, "build/x.c"))); err != nil {
		t.Fatal(err)
	}
	if output, err := p.run("make"); err == nil {
		t.Errorf("this can't work without the contents: %s", output)
	}
	expectList(t, "needed sources", strings.Fields(p.read("../state/needed_sources")), "source/x.c")
}

// TestCheckOfLibrary has a check of whether a library that got built has a function, like that
// of a project in a subdirectory. Nothing runs the output.
func TestCheckOfLibrary(t *testing.T) {
	const check = "int %s(void);\nint main(void) { return %s(); }\n"
	p := newProject(t, map[string]string{
		"Makefile":        "all: lib.a\n\tsh ./configure > result\nlib.a: a.o b.o\n\tar qc $@ $^\n",
		"a.c":             "int present(void) { return 0; }\n",
		"b.c":             "int another(void) { return 0; }\n",
		"conftest_yes.c":  strings.ReplaceAll(check, "%s", "present"),
		"conftest_no.c":   strings.ReplaceAll(check, "%s", "absent"),
		"conftest_none.c": "int main(void) { return 0; }\n",
		"configure":       "for n in yes no none; do gcc -o conftest conftest_$n.c lib.a 2>> log && echo $n; done; true\n",
	})
	if output, err := p.run("make"); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	expectList(t, "checks that succeeded", strings.Fields(p.read("result")), "yes", "none")
	if !strings.Contains(p.read("log"), "absent") {
		t.Error("the check didn't get the message of the linker")
	}
	if !p.isPlaceholder("a.o") {
		t.Error("a.o is not a placeholder")
	}
	// It doesn't ask for a program that got compiled for such a check already.
	p.write("../ask", "")
	if err := newStandIn(p.directory).askFor(mustRecipe(t, p, "conftest"), 1); err != nil {
		t.Error(err)
	}
	// It has to start again with the contents of sources, rather than have the wrong outcome.
	p.write("../narrowed", "a.c\nb.c")
	p.write("a.c", "")
	p.write("b.c", "")
	if output, err := p.run("sh", "-c", "rm -rf lib.a *.o ../state/actual; make"); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	needed := strings.Fields(p.read("../state/needed_sources"))
	slices.Sort(needed)
	expectList(t, "needed sources", slices.Compact(needed), "a.c", "b.c")
}

func TestOwnCompiler(t *testing.T) {
	files := map[string]string{
		"Makefile": "b.o: b.c stage/cc1\n\tgcc -Bstage/ -O2 -c b.c\nstage/cc1: cc1.o other.o\n\tmkdir -p stage\n\tgcc -o $@ cc1.o other.o\n",
		"cc1.c":    "int other(void);\nint main(void) { return other(); }\n",
		"other.c":  "int other(void) { return 0; }\n",
		"b.c":      "int b;\n",
	}
	p := newProject(t, files)
	p.write("../ask", "")
	if output, err := p.run("make"); err == nil {
		t.Fatalf("it didn't ask for the compiler: %s", output)
	}
	first, err := recipeOf(filepath.Join(p.root, "stage/cc1"))
	if err != nil {
		t.Fatal(err)
	}
	expectList(t, "needed programs", strings.Fields(p.read("../state/needed_programs")), first)
	if p.isPlaceholder("b.o") {
		t.Error("this compiled a file without the compiler")
	}
	// Something else provides the compiler to another build, which has the same recipe for it.
	if err := errors.Join(os.RemoveAll(p.directory+"/state"), os.Mkdir(p.directory+"/state", 0o755)); err != nil {
		t.Fatal(err)
	}
	p.write("../programs/"+first, "#!/bin/sh\nexit 0\n")
	if output, err := p.run("sh", "-c", "rm -r stage *.o; make"); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	if !p.isPlaceholder("b.o") {
		t.Fatal("b.o is not a placeholder")
	}
	recipe, err := recipeOf(filepath.Join(p.root, "b.o"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := newStandIn(p.directory).load(recipe)
	if err != nil {
		t.Fatal(err)
	}
	own := r.Programs[filepath.Join(p.root, "stage/cc1")]
	if own == nil {
		t.Fatalf("the recipe lacks the compiler: %v", r.Programs)
	}
	expectList(t, "recipes of the compiler", own.Recipes, first)
	if !slices.Contains(r.Machine, "-Bstage/") {
		t.Errorf("machine options = %q", r.Machine)
	}
}

// TestOwnPlugin links with a plugin and a script that the project itself creates.
func TestOwnPlugin(t *testing.T) {
	p := newProject(t, map[string]string{
		"Makefile": "libx.so: x.o plugin.so x.map\n\tgcc -shared -o $@ x.o -Wl,-plugin,$(CURDIR)/plugin.so -Wl,--version-script=x.map\n" +
			"plugin.so: plugin.c\n\tgcc -shared -fPIC -o $@ plugin.c\nx.map:\n\techo '{ global: x; };' > $@\n",
		"plugin.c": "int onload(void *v) { return 0; }\n",
		"x.c":      "int x;\n",
	})
	if output, err := p.run("make"); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	plugin, err := recipeOf(filepath.Join(p.root, "plugin.so"))
	if err != nil {
		t.Fatal(err)
	}
	recipe, err := recipeOf(filepath.Join(p.root, "libx.so"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := newStandIn(p.directory).load(recipe)
	if err != nil {
		t.Fatal(err)
	}
	own := r.Programs[filepath.Join(p.root, "plugin.so")]
	if own == nil {
		t.Fatalf("the recipe lacks the plugin: %v", r.Programs)
	}
	expectList(t, "recipes of the plugin", own.Recipes, plugin)
	expectList(t, "other files", slices.Sorted(maps.Keys(r.Files)), filepath.Join(p.root, "x.map"))
}

// TestTool has this program take the place of Bison, which needs an actual one.
func TestTool(t *testing.T) {
	const actual = "#!/bin/sh\n# Like bison -o x.c x.y\necho 'int parse(void) { return 7; }' > $2\ntouch ran\n"
	files := map[string]string{
		"Makefile": "main: main.o x.o\n\tgcc -o $@ main.o x.o\nx.c: x.y\n\tbison -o $@ x.y\n",
		"main.c":   "int parse(void);\nint main(void) { return parse() != 7; }\n",
		"x.y":      "#include \"x.h\"\n%defines\n",
		"x.h":      "",
	}
	start := func(t *testing.T, narrowed string) *project {
		p := newProject(t, files)
		p.write("../narrowed", narrowed)
		p.write("../tools/bison.actual", actual)
		if err := os.Chmod(filepath.Join(p.directory, "tools/bison.actual"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../stand-in", filepath.Join(p.directory, "tools/bison")); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", filepath.Join(p.directory, "tools")+":"+os.Getenv("PATH"))
		return p
	}
	t.Run("narrowed", func(t *testing.T) {
		p := start(t, "x.y\nmain.c\n")
		if output, err := p.run("make"); err != nil {
			t.Fatalf("%v: %s", err, output)
		}
		for _, line := range []string{generatedMarker + " x.y\n", "#include \"x.h\"\n"} {
			if !strings.Contains(p.read("x.c"), line) {
				t.Errorf("x.c lacks %q: %s", line, p.read("x.c"))
			}
		}
		if got := p.read("../state/stand_ins"); !strings.Contains(got, `"argv":["bison","-o","x.c","x.y"],"inputs":["x.y"]`) {
			t.Errorf("stand_ins = %s", got)
		}
		// Running the program needs all of it.
		if output, err := p.run("./main"); err == nil {
			t.Errorf("this can't have run: %s", output)
		}
		needed := strings.Fields(p.read("../state/needed_sources"))
		slices.Sort(needed)
		expectList(t, "needed sources", slices.Compact(needed), "main.c", "x.y")
	})
	t.Run("kept", func(t *testing.T) {
		// Others still lack their contents.
		p := start(t, "other.c\n")
		p.write("../kept", "main.c\nunused.c\n")
		if output, err := p.run("sh", "-c", "make && ./main"); err != nil {
			t.Fatalf("%v: %s", err, output)
		}
		if p.read("../state/stand_ins") != "" || p.read("ran") != "" {
			t.Error("the actual program didn't run")
		}
		if got := p.read("../state/used_sources"); got != "main.c\n" {
			t.Errorf("used_sources has %q", got)
		}
		if _, err := os.Stat(filepath.Join(p.root, "ran")); err != nil {
			t.Error(err)
		}
	})
	t.Run("check", func(t *testing.T) {
		// Configure scripts want to know what the program does.
		p := start(t, "x.y\n")
		if output, err := p.run("sh", "-c", "bison -o x.c x.y; exit $?"); err != nil || strings.Contains(p.read("x.c"), generatedMarker) {
			t.Errorf("%v: %s", err, output)
		}
	})
}

// TestMacroIncludes checks that a name that a macro stands for is relative to the file that
// includes it.
func TestMacroIncludes(t *testing.T) {
	root := testtree.Write(t, t.TempDir(), map[string]string{
		"build/main.c":      "#define BEFORE \"../b/before.c\"\n#include \"../src/a/user.c\"\n#define LATER \"later.c\"\n",
		"src/a/user.c":      "#include BEFORE\n#include LATER\n# include OPTION\n# include SYSTEM\n",
		"src/b/before.c":    "",
		"src/a/later.c":     "",
		"src/a/option.h":    "",
		"include/system.h":  "",
		"src/b/later.c":     "",
		"build/unused.c":    "",
		"src/a/unrelated.c": "",
	})
	s := &standIn{directory: t.TempDir(), root: root}
	c := parseCompilation([]string{"-nostdinc", "-D", "SYSTEM=<system.h>", "-D", "OPTION=\"option.h\"", "-D", "N=1", "-D", "X", "-I", root + "/include", "main.c"}, nil)
	headers, _, err := s.headers(c, root+"/build", root+"/build/main.c")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(headers)
	if want := []string{root + "/include/system.h", root + "/src/a/later.c", root + "/src/a/option.h", root + "/src/a/user.c", root + "/src/b/before.c"}; !slices.Equal(headers, want) {
		t.Errorf("got %q", headers)
	}
}

func TestExpandScripts(t *testing.T) {
	root := testtree.Write(t, t.TempDir(), map[string]string{
		"a.o": "", "b.o": "", "c.o": "",
		"list":    "INPUT (\na.o\n./b.o, -lm\n)\n",
		"other":   "INPUT ( a.o missing.o )",
		"command": "INPUT ( a.o ) SECTIONS { }",
		"open":    "INPUT ( a.o",
		// What GCC has for its own libraries.
		"gcc/libgcc_s.so":           "/* GNU ld script\n   Use the shared library.  */\nGROUP ( libgcc_s.so.1 -lgcc )\n",
		"gcc/libgcc_s.so.1":         "",
		"gcc/libgcc.a":              "",
		"gcc/libatomic_asneeded.so": "INPUT ( AS_NEEDED ( -latomic ) )",
		"gcc/libatomic.so":          "INPUT ( libatomic.so.1 )",
		"lib/libatomic.so.1":        "",
	})
	s := &standIn{directory: t.TempDir(), root: root}
	got := s.expandScripts(parseInvocation([]string{"-o", "x", "list", "c.o"}, root), root)
	expectList(t, "arguments", got, "-o", "x", "a.o", "./b.o", "-lm", "c.o")
	l := s.parseLink([]string{"-o", "x", "-Lgcc", "-Llib", "c.o", "-lgcc_s", "-latomic_asneeded"}, root)
	expectList(t, "arguments for libraries", l.args, "-o", "x", "-Lgcc", "-Llib", "c.o",
		"--start-group", root+"/gcc/libgcc_s.so.1", "-lgcc", "--end-group", "--push-state", "--as-needed", "-l:libatomic.so.1", "--pop-state")
	expectList(t, "inputs", slices.Sorted(maps.Values(l.files)),
		root+"/c.o", root+"/gcc/libgcc.a", root+"/gcc/libgcc_s.so.1", root+"/lib/libatomic.so.1")
	for _, name := range []string{"other", "command", "open", "c.o"} {
		if got := s.expandScripts(parseInvocation([]string{"-o", "x", name}, root), root); got != nil {
			t.Errorf("%s: got %q", name, got)
		}
	}
}

func TestReadKept(t *testing.T) {
	p := newProject(t, map[string]string{"a.c": "#include <a.h>\n", "b.c": ""})
	p.write("../kept", "a.c")
	s := newStandIn(p.directory)
	for _, name := range []string{"a.c", "b.c"} {
		if got, err := s.readCode(filepath.Join(s.root, name)); err != nil || string(got) != p.read(name) {
			t.Errorf("%s has %q: %v", name, got, err)
		}
	}
	// Looking for headers doesn't count as using it, unlike what else reads files.
	if got := p.read("../state/opened"); got != "a.c\n" {
		t.Errorf("opened = %q", got)
	}
}

// TestStopCommand has commands that could go on after the compiler that the project builds turns
// out to be missing.
func TestStopCommand(t *testing.T) {
	files := map[string]string{
		"Makefile": "all: other b.o checked\nother:\n\techo > $@\nchecked: stage/cc1\n\techo > $@; sh ./configure >> $@; echo $(after) >> $@\n" +
			"b.o: b.c stage/cc1\n\t-gcc -Bstage/ -O2 -c b.c || echo > $@\nstage/cc1: cc1.o other.o\n\tmkdir -p stage\n\tgcc -o $@ cc1.o other.o\n",
		"configure": "gcc -Bstage/ -O2 -c b.c -o conftest.o || echo it does not work\n",
		"cc1.c":     "int other(void);\nint main(void) { return other(); }\n",
		"other.c":   "int other(void) { return 0; }\n",
		"b.c":       "int b;\n",
	}
	p := newProject(t, files)
	p.write("../ask", "")
	p.write("../stop", "")
	output, _ := p.run("make", "-k")
	if p.read("other") == "" || p.read("checked") != "" || p.read("b.o") != "" {
		t.Errorf("checked = %q, b.o = %q: %s", p.read("checked"), p.read("b.o"), output)
	}
	stopped := p.read("../state/stopped")
	if strings.Count(stopped, "\n") != 2 || !strings.Contains(stopped, `|| echo \u003e b.o"]`) || !strings.Contains(stopped, `{"cwd":"`+p.root+`"`) {
		t.Errorf("stopped = %s", stopped)
	}
	if others := p.read("../state/not_stopped"); others != "" {
		t.Errorf("not stopped = %s", others)
	}
	// There is no command of Make, or Make uses what it writes.
	for _, command := range [][]string{{"gcc", "-Bstage/", "-c", "b.c"}, {"make", "other", "after=", "X=$(shell gcc -Bstage/ -c b.c; echo a)", "Y:=$(X)"}} {
		p.write("../state/not_stopped", "")
		p.write("Makefile", "Y := $(shell gcc -Bstage/ -c b.c; echo a)\nother:\n\techo $(Y)\n")
		output, _ := p.run(command[0], command[1:]...)
		if p.read("../state/not_stopped") == "" {
			t.Errorf("%q stopped something: %s", command, output)
		}
	}
}
