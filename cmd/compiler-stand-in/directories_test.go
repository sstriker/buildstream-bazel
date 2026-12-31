package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDirectories(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"include/sys", "real"} {
		if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"include/a.h", "include/sys/b.h", "real/c.h"} {
		if err := os.WriteFile(filepath.Join(root, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range map[string]string{"include/linked.h": "a.h", "include/broken.h": "none", "include/to": "../real"} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	d := &directories{}
	// It lists directories after a while, which shouldn't change anything.
	for range 2 * listFrom {
		for name, want := range map[string]bool{
			"a.h": true, "./a.h": true, "sys/b.h": true, "sys//b.h": true, "sys/../a.h": true, "linked.h": true, "to/c.h": true,
			"none.h": false, "sys": false, "sys/none.h": false, "none/a.h": false, "none/../a.h": false, "broken.h": false,
			"to": false, "to/none.h": false, "a.h/b.h": false,
		} {
			if got := d.isFile(root+"/include", name); got != want {
				t.Fatalf("%s: got %t", name, got)
			}
			if d.isFile(root+"/missing", name) {
				t.Fatalf("%s is in a directory that doesn't exist", name)
			}
		}
	}
	for name, want := range map[string]string{"include/a.h": "include/a.h", "include/linked.h": "include/a.h", "include/to/c.h": "real/c.h"} {
		resolved, err := filepath.EvalSymlinks(root)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := d.resolve(root + "/" + name); err != nil || got != resolved+"/"+want {
			t.Errorf("%s: got %q, %v", name, got, err)
		}
	}
	if got, err := d.resolve(root + "/include/broken.h"); err == nil {
		t.Errorf("got %q", got)
	}
}
