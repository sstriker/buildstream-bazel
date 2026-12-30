package images

import (
	"encoding/json"
	"io"
	"os"
	"reflect"
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func create(t *testing.T, public map[string]any, names ...string) *artifact.Artifact {
	t.Helper()
	tree, err := artifact.NewTree(t.TempDir() + "/root")
	check(t, err)
	for _, name := range names {
		full, err := tree.Locate(name)
		check(t, err)
		check(t, os.WriteFile(full, []byte(name), 0o644))
	}
	output := t.TempDir()
	check(t, artifact.Collect(tree.Root, output, public))
	a, err := artifact.Load(output)
	check(t, err)
	return a
}

func build(t *testing.T, text string, artifacts map[string]*artifact.Artifact) *artifact.Artifact {
	t.Helper()
	var element bstbuild.Element
	check(t, json.Unmarshal([]byte(text), &element))
	directory := t.TempDir()
	t.Chdir(directory)
	check(t, os.Mkdir("artifact", 0o755))
	b, err := bstbuild.New(&element, bstbuild.Paths{Output: directory + "/artifact"}, artifacts, io.Discard)
	check(t, err)
	_, err = b.Execute(Kinds[element.Type])
	check(t, err)
	a, err := artifact.Load(directory + "/artifact")
	check(t, err)
	return a
}

var public = map[string]any{
	"split-rules":          map[string]any{"devel": []any{"/include/**"}},
	"integration-commands": []any{"one", "two"},
}

func TestCompose(t *testing.T) {
	artifacts := map[string]*artifact.Artifact{
		"a.bst": create(t, public, "include/a.h", "lib/a"),
		"b.bst": create(t, public, "lib/b"),
	}
	result := build(t, `{
		"type": "compose", "exclude": ["devel"], "include-orphans": true, "public": {},
		"layout": [["/", ["a.bst", "b.bst"]]]
	}`, artifacts)
	files, err := result.Files()
	check(t, err)
	if !reflect.DeepEqual(files, []string{"lib/a", "lib/b"}) {
		t.Errorf("the image has %v", files)
	}
}

func TestCollectIntegration(t *testing.T) {
	artifacts := map[string]*artifact.Artifact{"a.bst": create(t, public), "b.bst": create(t, nil)}
	result := build(t, `{
		"type": "collect_integration", "path": "/etc/integrate", "public": {},
		"layout": [["/", ["a.bst", "b.bst"]]]
	}`, artifacts)
	const want = "#!/bin/sh\nset -e\n\n# integration commands from a.bst\none\n\ntwo\n\n"
	if got, err := os.ReadFile(result.Path + "/files/etc/integrate"); err != nil || string(got) != want {
		t.Errorf("the script is %q, %v", got, err)
	}
}

func TestMerge(t *testing.T) {
	directory := t.TempDir()
	for _, name := range []string{"from/both", "from/only", "to/both"} {
		check(t, os.MkdirAll(directory+"/"+name, 0o755))
		check(t, os.WriteFile(directory+"/"+name+"/"+name[:2], []byte(name), 0o644))
	}
	check(t, os.WriteFile(directory+"/from/file", []byte("new"), 0o644))
	check(t, os.WriteFile(directory+"/to/file", []byte("old"), 0o644))
	check(t, merge(directory+"/from", directory+"/to"))
	for name, want := range map[string]string{"both/fr": "from/both", "both/to": "to/both", "only/fr": "from/only", "file": "new"} {
		if got, err := os.ReadFile(directory + "/to/" + name); err != nil || string(got) != want {
			t.Errorf("%s is %q, %v", name, got, err)
		}
	}
	check(t, merge(directory+"/missing", directory+"/to"))
}
