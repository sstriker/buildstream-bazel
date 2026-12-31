package main

import (
	"debug/elf"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestChange(t *testing.T) {
	p := withStandInFor(t, newProject(t, map[string]string{
		"Makefile": `
main: clean.o
	gcc -o $@ clean.o
clean.o: whole.o options
	objcopy @options whole.o $@
whole.o: main.c a.c
	gcc -c main.c a.c
	gcc -r -nostdlib -o $@ main.o a.o
`,
		"options": "-R .removed\n",
		"main.c":  "extern int a;\nint main(void) { return a; }\n",
		"a.c":     "int a;\n__attribute__((section(\".removed\"), used)) static int removed = 1;\n__attribute__((section(\".remains\"), used)) static int remains = 1;\n",
	}), "objcopy")
	if output, err := p.run("make"); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	if !p.isPlaceholder("clean.o") {
		t.Error("something compiled this already")
	}
	if got, want := p.read("../state/changed"), p.root+"/whole.o\n"; got != want {
		t.Errorf("changed = %q, want %q", got, want)
	}
	// This has the build use the actual program.
	if output, err := p.run("./main"); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	f, err := elf.Open(filepath.Join(p.root, "main"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if f.Section(".removed") != nil || f.Section(".remains") == nil {
		t.Errorf("sections are %v", f.Sections)
	}
	// It doesn't list what it can't do.
	if err := os.Remove(filepath.Join(p.directory, "state/changed")); err != nil {
		t.Fatal(err)
	}
	if output, err := p.run("objcopy", "-O", "binary", "whole.o", "x"); err != nil {
		t.Errorf("%v: %s", err, output)
	}
	if _, err := os.Stat(filepath.Join(p.directory, "state/changed")); err == nil {
		t.Error("the output isn't an object")
	}
}

func TestParseChange(t *testing.T) {
	for arguments, want := range map[string]string{
		"-R .a --remove-section=.b -R.c -S in out": "-R .a --remove-section=.b -R.c -S|in out",
		"in out":                "|in out",
		"-O binary in out":      "|",
		"--new-option x in out": "|",
	} {
		options, operands := parseChange(strings.Fields(arguments))
		if got := strings.Join(options, " ") + "|" + strings.Join(operands, " "); got != want {
			t.Errorf("%s: got %q, want %q", arguments, got, want)
		}
	}
}
