package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestApplyMesonCommand(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "project"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "project", "meson.build"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		directory string
		command   []string
		options   []string
	}{
		{"project", []string{"setup", ".", "_builddir", "--prefix=/usr", "-Da=b"}, []string{"--prefix=/usr", "-Da=b"}},
		{"", []string{"setup", "--reconfigure", "build", "project", "-D", "a=b"}, []string{"-D", "a=b"}},
		{"project", []string{"setup", "build", "--strip"}, []string{"--strip"}},
	} {
		var a args
		if err := applyMesonCommand(&a, test.command, filepath.Join(root, test.directory)); err != nil {
			t.Errorf("%q: %v", test.command, err)
			continue
		}
		if want := filepath.Join(root, "project"); a.sourceRoot != want {
			t.Errorf("%q: source root is %q, want %q", test.command, a.sourceRoot, want)
		}
		if !slices.Equal(a.mesonExtraArgs, test.options) {
			t.Errorf("%q: options are %q, want %q", test.command, a.mesonExtraArgs, test.options)
		}
	}
	for _, command := range [][]string{{"compile"}, {"setup", "nowhere"}, {"setup", "project", "--prefix"}} {
		if err := applyMesonCommand(&args{}, command, root); err == nil {
			t.Errorf("%q: expected an error", command)
		}
	}
}
