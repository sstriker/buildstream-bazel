package main

import (
	"maps"
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/testtree"
)

func load(t *testing.T, files map[string]string) *artifact.Artifact {
	t.Helper()
	files["public.json"] = "{}"
	a, err := artifact.Load(testtree.Write(t, t.TempDir(), files))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestDifferences(t *testing.T) {
	// It has an entry for every kind of difference, next to one that is the same.
	created := testtree.Write(t, t.TempDir(), map[string]string{"0": "text", "1": "other"})
	index := load(t, map[string]string{
		"tree.json": `{"directories": [], "links": {"cache/link": "x"}}`, "files/index": "new", "files/cache/a": "a", "files/cache/b": "b",
	})
	expected := load(t, map[string]string{
		"tree.json":        `{"directories": ["d", "e"], "links": {"l": "x", "m": "x", "var/cache/link": "x"}}`,
		"files/etc/same":   "text",
		"files/etc/differ": "text",
		"files/index":      "old", "files/var/cache/a": "a", "files/var/cache/b": "c", "files/missing": "", "files/installed": "whatever",
	})
	zero, one, number := "0", "1", 0
	i := &image{
		Directories: []string{"d", "f"},
		Files: map[string]file{
			"etc/same": {Created: &zero}, "etc/differ": {Created: &one}, "index": {Index: &number, Path: "index"},
			"installed": {Path: "installed"}, "extra": {},
		},
		Indexes: map[string]file{"var/cache": {Index: &number, Path: "/cache"}},
		Links:   map[string]string{"l": "x", "m": "y"},
	}
	result, err := differences(i, created, expected, []*artifact.Artifact{index})
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(result, map[string]string{
		"e": "missing directory", "f": "extra directory", "m": "target of symlink", "missing": "missing file", "extra": "extra file",
		"etc/differ": "contents, by a command", "index": "contents, by an action", "var/cache/b": "contents, by an action",
	}) {
		t.Errorf("%q", result)
	}
}
