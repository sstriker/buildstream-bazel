package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// described is a project that links in two steps like the C library does, which needs to know
// what is in objects.
var described = map[string]string{
	"Makefile": `
all: symbols.txt list.txt
symbols.txt: libx.a
	nm libx.a > $@
libx.a: a.c b.c unused.c
	gcc -c a.c b.c unused.c
	ar rc $@ a.o b.o unused.o
main.o: main.c
	gcc -c main.c
whole.o: main.o libx.a
	gcc -r -nostdlib -o $@ main.o libx.a -Wl,-Map,whole.map.new
	mv whole.map.new whole.map
main: whole.o
	gcc -o $@ whole.o
list.txt: main
	./main && sed -n 's/^.*(\([^)]*\.o\))$$/\1/p' whole.map | sort -u > $@
`,
	"main.c":   "int a(void);\nint main(void) { return a(); }\n",
	"a.c":      "int b(void);\nint a(void) { return b(); }\n",
	"b.c":      "int b(void) { return 0; }\n",
	"unused.c": "int unused;\n",
}

func newDescribed(t *testing.T) *project {
	return withStandInFor(t, newProject(t, described), "nm")
}

// withStandInFor has the stand-in take the place of a program that commands run.
func withStandInFor(t *testing.T, p *project, program string) *project {
	t.Helper()
	actual, err := exec.LookPath(program)
	if err != nil {
		t.Skip(err)
	}
	for name, target := range map[string]string{program: "../stand-in", program + ".actual": actual} {
		if err := os.Symlink(target, filepath.Join(p.directory, "bin", name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", filepath.Join(p.directory, "bin")+":"+os.Getenv("PATH"))
	return p
}

// createMap does what build-tracer has happen once something opens the map.
func createMap(t *testing.T, p *project) error {
	t.Helper()
	path, err := os.Readlink(filepath.Join(p.root, "whole.map"))
	if err != nil {
		t.Fatal(err)
	}
	output, err := p.run(filepath.Join(p.directory, "bin", libraryCreator), path)
	t.Log(output)
	return err
}

func TestInspect(t *testing.T) {
	p := newDescribed(t)
	if output, err := p.run("make", "main", "symbols.txt"); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	if p.read("whole.map") != "" || !p.isPlaceholder("whole.o") {
		t.Error("something compiled this already")
	}
	symbols := p.read("symbols.txt")
	for _, name := range []string{"a.o:", " T a\n", "unused.o:", " unused\n"} {
		if !strings.Contains(symbols, name) {
			t.Errorf("symbols.txt lacks %q: %s", name, symbols)
		}
	}
	if err := createMap(t, p); err != nil {
		t.Fatal(err)
	}
	if output, err := p.run("make"); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	if got := p.read("list.txt"); got != "a.o\nb.o\n" {
		t.Errorf("list.txt = %q", got)
	}
	if !strings.Contains(p.read("whole.map"), p.root+"/libx.a(a.o)") && !strings.Contains(p.read("whole.map"), "\nlibx.a(a.o)") {
		t.Errorf("this lacks the original path: %s", p.read("whole.map"))
	}
}

// TestShareArchives has several programs that run, which link with the same library.
func TestShareArchives(t *testing.T) {
	p := newDescribed(t)
	p.write("Makefile", `
all: names.txt
	./one
	./two
libx.a: a.c b.c
	gcc -c a.c b.c
	ar rcs $@ a.o b.o
liby.a: libx.a
	cp libx.a $@
one two: libx.a main.c
	gcc -o $@ main.c libx.a
names.txt: libx.a liby.a one two
	nm libx.a liby.a > $@
`)
	p.write("main.c", "int main(void) { return 0; }\n")
	if output, err := p.run("make"); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	created, err := filepath.Glob(filepath.Join(p.directory, "state/archives/*/*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(created) != 2 || filepath.Base(created[0]) != "archive.a" || filepath.Base(created[1]) != "lock" {
		t.Errorf("expected one archive, and no other files: %q", created)
	}
	for _, name := range []string{"libx.a:", "liby.a:"} {
		if got := p.read("names.txt"); !strings.Contains(got, name) {
			t.Errorf("names.txt lacks %s %s", name, got)
		}
	}
}

// TestAskForInspected is for when something else can compile what the build inspects.
func TestAskForInspected(t *testing.T) {
	p := newDescribed(t)
	p.write("../ask", "")
	p.write("Makefile", strings.Replace(described["Makefile"], "gcc -c a.c b.c unused.c", "gcc -c a.c b.c unused.c $(EXTRA)", 1))
	if output, err := p.run("make", "main", "symbols.txt"); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	if symbols := p.read("symbols.txt"); strings.Contains(symbols, " T a\n") {
		t.Errorf("this did not ask: %s", symbols)
	}
	needed := strings.Fields(p.read("../state/inspected"))
	if len(slices.Compact(slices.Sorted(slices.Values(needed)))) != 3 {
		t.Errorf("needs %q", needed)
	}
	if err := createMap(t, p); err != nil {
		// Few enough to compile.
		t.Error(err)
	}
}

// TestInspectOutlines is for when something else created outlines of what the build inspects.
func TestInspectOutlines(t *testing.T) {
	p := newDescribed(t)
	if output, err := p.run("make", "libx.a"); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	// Another object tells which one this used.
	if output, err := p.run("/bin/sh", "-c", "echo 'int outline;' | gcc -x c -c -o ../outline.o -"); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	p.write("../outlines/"+mustRecipe(t, p, "a.o"), p.read("../outline.o"))
	if output, err := p.run("nm", "libx.a"); err != nil || !strings.Contains(output, " outline\n") || !strings.Contains(output, " unused\n") {
		t.Errorf("%v: %s", err, output)
	}
	if output, err := p.run("nm", "-S", "libx.a"); err != nil || strings.Contains(output, " outline\n") || !strings.Contains(output, " a\n") {
		t.Errorf("%v: %s", err, output)
	}
}

func TestOutlinesSuffice(t *testing.T) {
	for command, want := range map[string]bool{
		"objdump -h a.o":                   true,
		"x86_64-linux-gnu-objdump -hw a.o": true,
		"objdump -d a.o":                   false,
		"objdump --section=.text -h a.o":   false,
		"nm --defined-only -gP a.o":        true,
		"nm -n a.o":                        false,
		"readelf -sW a.o":                  true,
		"readelf @arguments":               false,
	} {
		args := strings.Fields(command)
		if got := outlinesSuffice(args[0], args[1:]); got != want {
			t.Errorf("%s: %t", command, got)
		}
	}
}
