package main

import (
	"slices"
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/testtree"
)

func TestDifferences(t *testing.T) {
	found := testtree.Write(t, t.TempDir(), map[string]string{
		"tree.json":   `{"directories": ["usr", "usr/extra"], "links": {"usr/l": "a", "usr/m": "a"}}`,
		"public.json": `{}`, "uses.json": `[]`, "generated.json": `{}`, "needed.json": `{}`,
		"placeholders.json":     `{"usr/lib/liba.so": "library", "usr/bin/gone": "program"}`,
		"files/usr/include/a.h": "same", "files/usr/include/b.h": "old", "files/usr/include/only.h": "",
		"files/usr/lib/liba.so": "", "files/usr/bin/gone": "",
	})
	expected := testtree.Write(t, t.TempDir(), map[string]string{
		"tree.json": `{"directories": ["usr", "usr/lib/debug/x"], "links": {"usr/l": "a", "usr/m": "b"}}`, "public.json": `{}`,
		"files/usr/include/a.h": "same", "files/usr/include/b.h": "new",
		"files/usr/lib/liba.so": "ELF", "files/usr/lib/debug/liba.so": "DWARF", "files/usr/bin/new": "x",
	})
	result, err := differences(found, expected)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(result, []string{"usr/bin/gone", "usr/bin/new", "usr/extra", "usr/include/b.h", "usr/include/only.h", "usr/m"}) {
		t.Errorf("%q", result)
	}
	if _, err := differences(expected, expected); err == nil {
		t.Error("an artifact is not an interface")
	}
}
