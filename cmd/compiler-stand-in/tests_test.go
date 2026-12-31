package main

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/testrun"
)

func TestRunTests(t *testing.T) {
	const code = "int main(void) { return 0; }\n"
	p := newProject(t, map[string]string{
		"Makefile": `
all: tool
gen: gen.c
	gcc -o $@ gen.c
cases.h: gen
	./gen > $@
check: tool one two cases.h
	MODE=fast ./one a.txt --x
	cd data && ../two > two.log
	! ./two
	sh run.sh
	./tool | grep -q x
	./tool < Makefile
`,
		"gen.c":    "#include <stdio.h>\nint main(void) { return puts(\"#define CASE 1\") < 0; }\n",
		"one.c":    code,
		"two.c":    code,
		"tool.c":   code,
		"run.sh":   "./tool\n",
		"a.txt":    "",
		"data/x":   "",
		"other.mk": "",
	})
	if output, err := p.run("make", "CFLAGS=-O1"); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	p.write("../recording/1.trace", fmt.Sprintf("cwd:%q  execve(\"/usr/bin/make\", [\"make\", \"CFLAGS=-O1\"], 0x0) = 0\n", p.root))
	if err := os.Symlink("../stand-in", filepath.Join(p.directory, "bin", testRunner)); err != nil {
		t.Fatal(err)
	}
	if output, err := p.run(filepath.Join(p.directory, "bin", testRunner)); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	if got := strings.TrimSpace(p.read("cases.h")); got != "#define CASE 1" {
		t.Errorf("cases.h = %q", got)
	}
	runs, err := bstbuild.ReadLines[testrun.Run](filepath.Join(p.directory, "state", testrun.RunsFile))
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		program, args, directory, name, unsupported string
		only                                        bool
	}
	want := []result{
		{"one", "a.txt --x", ".", "", "", true},
		{"two", "", "data", "two", "", true},
		{"two", "", ".", "", "it needs to fail", true},
		{"tool", "", ".", "", "a script runs it", false},
		{"tool", "", ".", "", "something uses its output", false},
		{"tool", "", ".", "", "it gets input", false},
	}
	if len(runs) != len(want) {
		t.Fatalf("got %+v", runs)
	}
	for i, r := range runs {
		program, _ := filepath.Rel(p.root, r.Program)
		directory, _ := filepath.Rel(p.root, r.Directory)
		if got := (result{program, strings.Join(r.Args, " "), directory, r.Name, r.Unsupported, r.OnlyTest}); got != want[i] {
			t.Errorf("got %+v, want %+v", got, want[i])
		}
	}
	if got := runs[0].Environment; !maps.Equal(got, map[string]string{"MODE": "fast"}) {
		t.Errorf("environment = %q", got)
	}
}
