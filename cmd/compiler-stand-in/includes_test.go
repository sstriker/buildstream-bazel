package main

import (
	"slices"
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/testtree"
)

// TestIncludeThroughMissing is for a path that leaves a directory that only is in one of the
// directories that the compiler searches. Creating it in the other would have the compiler
// find another file.
func TestIncludeThroughMissing(t *testing.T) {
	p := newProject(t, map[string]string{
		"Makefile": `
main: main.c
	gcc -c -Ibuilt -I. main.c
	gcc -o $@ main.o
`,
		"main.c":         "#include <sub/../value.h>\nint main(void) { return VALUE; }\n",
		"sub/other.h":    "",
		"value.h":        "#define VALUE 0\n",
		"built/value.h":  "#define VALUE 1\n",
		"built/unused.h": "",
	})
	h := &headerSearch{cwd: p.root, files: &directories{}}
	if got := h.locate("built", "sub/../value.h"); got != "" {
		t.Errorf("found %s", got)
	}
	if got, want := h.locate(".", "sub/../value.h"), p.root+"/value.h"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if output, err := p.run("make"); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	if output, err := p.run("./main"); err != nil {
		t.Errorf("%v: %s", err, output)
	}
}

// TestBuiltNames checks that this finds files that macros build the names of.
func TestBuiltNames(t *testing.T) {
	root := testtree.Write(t, t.TempDir(), map[string]string{
		"x86_init.c":        "#define PASTE_1(a, b) a##b\n#define PASTE(a, b) PASTE_1(a, b)\n#include \"common.c\"\n",
		"common.c":          "#define STRING_1(x) #x\n#define STRING(x) STRING_1(x)\n#define TYPES STRING(PASTE(BACKEND, reloc.def))\n#include TYPES\n#include HEADER(elf) // comment\n",
		"x86_reloc.def":     "#include HEADER(dw)\n",
		"arm_reloc.def":     "",
		"include/libelf.h":  "#define HEADER(name) <lib##name.h>\n",
		"include/libdw.h":   "",
		"include/unused.h":  "",
		"include/options.h": "#include <libelf.h>\n",
	})
	s := &standIn{directory: t.TempDir(), root: root}
	c := parseCompilation([]string{"-nostdinc", "-D", "BACKEND=x86_", "-include", "include/options.h", "-I", "include", "x86_init.c"}, nil)
	headers, _, err := s.headers(c, root, root+"/x86_init.c")
	if err != nil {
		t.Fatal(err)
	}
	expectList(t, "headers", slices.Sorted(slices.Values(headers)),
		root+"/common.c", root+"/include/libdw.h", root+"/include/libelf.h", root+"/include/options.h", root+"/x86_reloc.def")
}
