package unitbuild

import (
	"maps"
	"os/exec"
	"slices"
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// TestLibraries has libraries with two links to each, like the ones of zstd. A program only
// names the first, but what gets linked to it has the other.
func TestLibraries(t *testing.T) {
	t.Chdir(t.TempDir())
	write(t, "units/units.json", `{"root": "/build"}`)
	write(t, "units/recipes/one.json", `{"linker": "ld", "directory": "/build", "args": ["/usr/lib/libx.so"],
		"inputs": {"0": {"path": "/usr/lib/libx.so"}}}`)
	write(t, "a/files/usr/lib/unrelated.so", "")
	write(t, "empty.c", "")
	links := map[string]string{}
	for _, command := range [][]string{
		{"-Wl,-soname,liby.so.1", "empty.c", "-o", "a/files/usr/lib/liby.so.1.2"},
		{"-Wl,-soname,libx.so.1", "-Wl,--no-as-needed", "empty.c", "-o", "a/files/usr/lib/libx.so.1.2", "a/files/usr/lib/liby.so.1.2"},
	} {
		if output, err := exec.Command("gcc", append([]string{"-shared", "-nostdlib"}, command...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, output)
		}
	}
	for _, name := range []string{"libx.so", "libx.so.1", "liby.so", "liby.so.1"} {
		links["usr/lib/"+name] = name[:4] + ".so.1.2"
	}
	in := &Inputs{Units: "units", Artifacts: map[string]*artifact.Artifact{"a.bst": {Path: "a", Links: links}}}
	if err := Libraries([]bstbuild.Location{{Directory: "/", Elements: []string{"a.bst"}}}, in, "output"); err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := pyjson.ReadFile("output/links.json", &got); err != nil {
		t.Fatal(err)
	}
	want := []string{"/usr/lib/libx.so", "/usr/lib/libx.so.1", "/usr/lib/liby.so.1"}
	if names := slices.Sorted(maps.Keys(got)); !slices.Equal(names, want) {
		t.Errorf("links are %q", names)
	}
	for name, exists := range map[string]bool{"libx.so.1.2": true, "liby.so.1.2": true, "unrelated.so": false} {
		if artifact.IsFile("output/root/usr/lib/"+name) != exists {
			t.Errorf("whether it has %s isn't %v", name, exists)
		}
	}
}
