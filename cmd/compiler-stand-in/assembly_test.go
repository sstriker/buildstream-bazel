package main

import (
	"debug/elf"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestMergeActualObject is for an object with code that the build pipes to the compiler, as
// the C library does for system calls. That's not a placeholder, unlike what it's merged with.
func TestMergeActualObject(t *testing.T) {
	p := newProject(t, map[string]string{
		"Makefile": `
main: main.o whole.o
	gcc -o $@ main.o whole.o
whole.o: libx.a
	gcc -r -nostdlib -o $@ -Wl,--whole-archive libx.a
libx.a: a.c
	gcc -c a.c
	(echo '.globl b'; echo 'b: xor %eax,%eax'; echo ' ret') | gcc -c -x assembler-with-cpp -Wa,--noexecstack -o b.o -
	ar rc $@ a.o b.o
main.o: main.c
	gcc -c main.c
`,
		"main.c": "int a(void);\nint main(void) { return a(); }\n",
		"a.c":    "int b(void);\nint a(void) { return b(); }\n",
	})
	if output, err := p.run("make"); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	if !p.isPlaceholder("whole.o") || p.isPlaceholder("b.o") {
		t.Error("only b.o should be an actual one")
	}
	if output, err := p.run("./main"); err != nil {
		t.Errorf("%v: %s", err, output)
	}
}

// TestAssemblerOptions is for options that the driver doesn't tell the compiler about.
func TestAssemblerOptions(t *testing.T) {
	p := newProject(t, map[string]string{
		"Makefile": `
main: main.c a.S
	gcc -c -g -Wa,--noexecstack a.S
	gcc -c main.c
	gcc -o $@ main.o a.o
`,
		"main.c": "int a(void);\nint main(void) { return a(); }\n",
		"a.S":    ".globl a\na: xor %eax,%eax\n ret\n",
	})
	if output, err := p.run("make"); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	if output, err := p.run("./main"); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	f, err := elf.Open(filepath.Join(p.root, "main"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if f.Section(".debug_line") == nil {
		t.Error("this lacks debug information")
	}
	for _, program := range f.Progs {
		if program.Type == elf.PT_GNU_STACK && program.Flags&elf.PF_X != 0 {
			t.Error("the stack is executable")
		}
	}
	got := assemblerOptions(strings.Fields("gcc -Wa,-a -c -Xassembler -b x.S -Xassembler"))
	if want := []string{"-Wa,-a", "-Xassembler", "-b"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
