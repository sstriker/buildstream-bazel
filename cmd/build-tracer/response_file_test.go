package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestSplitResponseFile(t *testing.T) {
	got := splitResponseFile("a.o \"b c.o\"\n'-DX=\"y\"' d\\ e.o\t'' \\\"f\n")
	want := []string{"a.o", "b c.o", `-DX="y"`, "d e.o", "", `"f`}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestExpandResponseFiles(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{"x.rsp": "a.o @y.rsp", "y.rsp": "b.o", "loop.rsp": "@loop.rsp"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct{ argv, want []string }{
		{[]string{"ar", "rcs", "x.a", "@x.rsp"}, []string{"ar", "rcs", "x.a", "a.o", "b.o"}},
		{[]string{"/usr/bin/x86_64-linux-gnu-gcc", "@" + dir + "/y.rsp"}, []string{"/usr/bin/x86_64-linux-gnu-gcc", "b.o"}},
		{[]string{"gcc", "@missing.rsp"}, []string{"gcc", "@missing.rsp"}},
		{[]string{"echo", "@y.rsp"}, []string{"echo", "@y.rsp"}},
		{[]string{"ld", "@loop.rsp"}, []string{"ld", "@loop.rsp"}},
	} {
		if got := expandResponseFiles(dir, c.argv); !slices.Equal(got, c.want) {
			t.Errorf("expandResponseFiles(%q) = %q, want %q", c.argv, got, c.want)
		}
	}
}
