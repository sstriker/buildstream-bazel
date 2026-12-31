package main

import "testing"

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
