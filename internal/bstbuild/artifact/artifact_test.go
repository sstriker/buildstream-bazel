package artifact

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"reflect"
	"regexp"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"
)

func write(t *testing.T, name, content string) {
	t.Helper()
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newTree(t *testing.T) *Tree {
	t.Helper()
	tree, err := NewTree(t.TempDir() + "/root")
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func TestTreeFollowsLinksInsideOfRoot(t *testing.T) {
	tree := newTree(t)
	if _, err := tree.Directory("usr/lib"); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"lib": "/usr/lib", "usr/lib64": "../../../usr/lib"} {
		if err := os.Symlink(target, tree.Root+"/"+name); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"/lib/a", "usr/lib64/a", "usr/lib/a/"} {
		if got, err := tree.Directory(name); err != nil || got != "usr/lib/a" {
			t.Errorf("Directory(%q) = %q, %v", name, got, err)
		}
		if got := Follow(tree.Root, name); got != "usr/lib/a" {
			t.Errorf("Follow(%q) = %q", name, got)
		}
	}
	if err := os.Symlink("loop", tree.Root+"/loop"); err != nil {
		t.Fatal(err)
	}
	if got, err := tree.Directory("loop/a"); err == nil {
		t.Errorf("a link to itself leads to %q", got)
	}
}

// Actions run commands in the same sandbox at the same time.
func TestTreeAtTheSameTime(t *testing.T) {
	tree := newTree(t)
	var group sync.WaitGroup
	for range 20 {
		group.Go(func() {
			for i := range 50 {
				if _, err := tree.Directory(fmt.Sprintf("usr/%d/sub", i)); err != nil {
					t.Error(err)
				}
			}
		})
	}
	group.Wait()
}

func TestReplaceKeepsDirectoriesThatAreNotEmpty(t *testing.T) {
	tree := newTree(t)
	for _, name := range []string{"empty", "full/directory"} {
		if _, err := tree.Directory(name); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := tree.Replace("empty"); err != nil || got == "" || Exists(tree.Root+"/empty") {
		t.Errorf("Replace(empty) = %q, %v", got, err)
	}
	if got, err := tree.Replace("full"); err != nil || got != "" {
		t.Errorf("Replace(full) = %q, %v", got, err)
	}
}

func TestGlobToRegexp(t *testing.T) {
	for _, test := range []struct {
		glob, name string
		want       bool
	}{
		{"/usr/lib/lib*.so", "/usr/lib/liba.so", true},
		{"/usr/lib/lib*.so", "/usr/lib/lib/a.so", false},
		{"/usr/**", "/usr/a/b", true},
		{"/usr/**/b", "/usr/a/x/b", true},
		{"/usr/?", "/usr/a", true},
		{"/usr/[!a]", "/usr/a", false},
		{"/a+b", "/a+b", true},
	} {
		if got := regexp.MustCompile(`\A` + GlobToRegexp(test.glob) + `\z`).MatchString(test.name); got != test.want {
			t.Errorf("%s matches %s: %t", test.glob, test.name, got)
		}
	}
}

func TestFilter(t *testing.T) {
	a := &Artifact{Public: map[string]any{"split-rules": map[string]any{
		"devel":   []any{"/usr/include/**", "/usr/lib/*.so"},
		"runtime": []any{"/usr/lib/**"},
	}}}
	for _, test := range []struct {
		include, exclude []string
		orphans          bool
		want             []string
	}{
		{nil, nil, false, []string{"usr/include/a.h", "usr/lib/a.so", "usr/lib/a.so.1"}},
		{[]string{"runtime"}, []string{"devel"}, false, []string{"usr/lib/a.so.1"}},
		{[]string{"devel"}, nil, true, []string{"usr/include/a.h", "usr/lib/a.so", "usr/share/doc"}},
	} {
		selected, err := a.Filter(test.include, test.exclude, test.orphans)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, name := range []string{"usr/include/a.h", "usr/lib/a.so", "usr/lib/a.so.1", "usr/share/doc"} {
			if selected(name) {
				got = append(got, name)
			}
		}
		if !reflect.DeepEqual(got, test.want) {
			t.Errorf("Filter(%v, %v, %t) selects %v instead of %v", test.include, test.exclude, test.orphans, got, test.want)
		}
	}
}

// An artifact has the same files after it got staged and collected again.
func TestCollectAndStage(t *testing.T) {
	testCollectAndStage(t, t.TempDir(), t.TempDir())
}

// It can't rename or link files then.
func TestCollectAndStageAcrossFileSystems(t *testing.T) {
	other, err := os.MkdirTemp("/dev/shm", "artifact-")
	if err != nil {
		t.Skip(err)
	}
	defer os.RemoveAll(other)
	here := t.TempDir()
	write(t, here+"/file", "")
	if err := os.Rename(here+"/file", other+"/file"); !errors.Is(err, syscall.EXDEV) {
		t.Skip("there is only one file system")
	}
	testCollectAndStage(t, other, here)
}

func testCollectAndStage(t *testing.T, sandboxes, output string) {
	tree, err := NewTree(sandboxes + "/first")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tree.Directory("usr/empty"); err != nil {
		t.Fatal(err)
	}
	write(t, tree.Root+"/usr/file", "content")
	changed := time.Unix(946684800, 0)
	if err := errors.Join(os.Chmod(tree.Root+"/usr/file", 0o755), os.Chtimes(tree.Root+"/usr/file", changed, changed)); err != nil {
		t.Fatal(err)
	}
	// Names don't have to be UTF-8.
	if err := os.Symlink("file", tree.Root+"/usr/link\xff"); err != nil {
		t.Fatal(err)
	}
	if err := Collect(tree.Root, output, map[string]any{"environment": map[string]any{"A": "b"}}); err != nil {
		t.Fatal(err)
	}
	a, err := Load(output)
	if err != nil {
		t.Fatal(err)
	}
	if !a.Built || !reflect.DeepEqual(a.Directories, []string{"usr", "usr/empty"}) ||
		!reflect.DeepEqual(a.Links, map[string]string{"usr/link\xff": "file"}) ||
		!reflect.DeepEqual(a.Environment(), map[string]string{"A": "b"}) {
		t.Errorf("the artifact is %+v", a)
	}
	staged, err := NewTree(sandboxes + "/second")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Stage(staged, "/sub", nil); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(staged.Root + "/sub/usr/file"); err != nil || info.Mode() != 0o755 || !info.ModTime().Equal(changed) {
		t.Errorf("the file has %v, %v", info, err)
	}
	if data, err := os.ReadFile(staged.Root + "/sub/usr/link\xff"); err != nil || string(data) != "content" {
		t.Errorf("the link refers to %q, %v", data, err)
	}
	if !IsDirectory(staged.Root + "/sub/usr/empty") {
		t.Error("the empty directory is missing")
	}
}

func TestWalk(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.MkdirAll("dir/below", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing", "dir/below/link"); err != nil {
		t.Fatal(err)
	}
	for root, expected := range map[string][]string{
		".":   {"dir", "dir/below", "dir/below/link"},
		"dir": {"below", "below/link"},
	} {
		var names []string
		if err := Walk(root, func(name string, _ fs.DirEntry) error {
			names = append(names, name)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(names, expected) {
			t.Errorf("%s has %q", root, names)
		}
	}
}
