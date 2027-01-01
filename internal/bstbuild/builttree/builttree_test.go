package builttree

import (
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

func TestOrder(t *testing.T) {
	at := func(seconds int64) time.Time { return time.Unix(seconds, 0) }
	got := Order(map[string]time.Time{"prog": at(30), "a.c": at(1), "b.c": at(1), "a.o": at(20)})
	if want := [][]string{{"a.c", "b.c"}, {"a.o"}, {"prog"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestStage(t *testing.T) {
	directory := t.TempDir()
	if err := os.MkdirAll(directory+"/files/tree/src", 0o755); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]os.FileMode{"tree/src/a.c": 0o644, "tree/tool": 0o755} {
		if err := os.WriteFile(directory+"/files/"+name, []byte(name), mode); err != nil {
			t.Fatal(err)
		}
	}
	written := &Description{Root: "/build", Order: [][]string{{"src/a.c"}, {"tool"}}}
	for _, err := range []error{
		written.Write(directory),
		pyjson.WriteFile(directory+"/public.json", map[string]any{}),
		pyjson.WriteFile(directory+"/tree.json", map[string]any{"directories": []string{"tree", "tree/empty", "tree/src"}, "links": map[string]string{"tree/link": "tool"}}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	a, err := artifact.Load(directory)
	if err != nil {
		t.Fatal(err)
	}
	d := &Description{}
	if err := pyjson.ReadFile(directory+"/files/"+DescriptionFile, d); err != nil {
		t.Fatal(err)
	}
	tree, err := artifact.NewTree(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := d.Stage(a, tree, now); err != nil {
		t.Fatal(err)
	}
	stat := func(name string) os.FileInfo {
		info, err := os.Stat(tree.Root + "/build/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	if !stat("empty").IsDir() || stat("link").Mode()&0o111 == 0 {
		t.Error("the tree lacks something")
	}
	source, tool := stat("src/a.c").ModTime(), stat("tool").ModTime()
	if !source.Before(tool) || tool.After(now) || source.Before(now.Add(-time.Second)) {
		t.Errorf("times are %s and %s, at %s", source, tool, now)
	}
	// What tests write doesn't change the artifact.
	if err := os.WriteFile(tree.Root+"/build/tool", nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(directory + "/files/tree/tool"); string(data) != "tree/tool" {
		t.Error("the tree has links to files of the artifact")
	}
}
