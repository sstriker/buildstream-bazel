package unitbuild

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
)

func write(t *testing.T, name, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDistribute(t *testing.T) {
	t.Chdir(t.TempDir())
	write(t, "units/recipes/one.json", `{"compiler": "cc1", "directory": "/build", "source": "/build/a.c", "headers": "h", "args": []}`)
	write(t, "units/recipes/two.json", `{"linker": "ld", "directory": "/build", "args": []}`)
	write(t, "units/units.json", `{"root": "/build", "headers": {"h": ["/build/sub/", "/build/config.h", "/usr/include/x.h", "/usr/include/stdio.h"]},
		"installed": {"usr/share/data": {"source": "data"}},
		"files": {"/build/a.c": {"source": "a.c"}, "/build/config.h": {"generated": "config.h"}, "/usr/include/x.h": {"element": "x.bst", "path": "usr/include/x.h"},
			"/usr/include/stdio.h": {"element": "gcc.bst", "path": "usr/include/stdio.h"}}}`)
	write(t, "units/generated/config.h", "generated")
	write(t, "sources/a.c", "code")
	write(t, "sources/data", "data")
	write(t, "x/files/usr/include/x.h", "header")
	in := &Inputs{
		Units: "units", Sources: "sources", Staged: map[string]bool{"gcc.bst": true},
		Artifacts: map[string]*artifact.Artifact{"x.bst": {Path: "x", Interface: &artifact.Interface{}}},
	}
	if err := Distribute(in, "installed", []string{"group0", "group1", "group2"}); err != nil {
		t.Fatal(err)
	}
	groups, _ := filepath.Glob("group*/recipes/*")
	if len(groups) != 1 || filepath.Base(groups[0]) != "one.json" {
		t.Fatalf("groups have %q", groups)
	}
	group := filepath.Dir(filepath.Dir(groups[0]))
	for name, contents := range map[string]string{
		group + "/root/build/a.c": "code", group + "/root/build/config.h": "generated", group + "/root/usr/include/x.h": "header", "installed/data": "data",
	} {
		if data, err := os.ReadFile(name); err != nil || string(data) != contents {
			t.Errorf("%s has %q: %v", name, data, err)
		}
	}
	if artifact.Exists(group + "/root/usr/include/stdio.h") {
		t.Error("a group has a file of the compiler")
	}
	directories, err := readDirectories(group)
	if err != nil || len(directories) != 2 {
		t.Errorf("directories are %q: %v", directories, err)
	}
	in.Artifacts["x.bst"].Interface.Placeholders = map[string]string{"usr/include/x.h": "file"}
	if err := Distribute(in, "installed", []string{"group3"}); err == nil {
		t.Error("a placeholder got used as a header")
	}
}

// TestDistributePrograms has a recipe that runs a compiler of the element itself.
func TestDistributePrograms(t *testing.T) {
	t.Chdir(t.TempDir())
	write(t, "units/recipes/one.json", `{"compiler": "/build/cc1", "directory": "/build", "source": "/build/a.c", "headers": "h", "args": [],
		"programs": {"/build/cc1": {"path": "/build/cc1", "recipes": ["two"]}, "/build/as": {"path": "/build/as", "contents": "script"}}}`)
	write(t, "units/units.json", `{"root": "/build", "headers": {"h": []}, "installed": {}, "files": {"/build/a.c": {"source": "a.c"}}}`)
	write(t, "units/contents/script", "#!/bin/sh")
	write(t, "sources/a.c", "code")
	in := &Inputs{Units: "units", Sources: "sources"}
	if err := Distribute(in, "installed", []string{"without"}); err == nil {
		t.Error("nothing provides the compiler")
	}
	write(t, "programs/two", "compiler")
	in.Programs = "programs"
	if err := Distribute(in, "installed2", []string{"group"}); err != nil {
		t.Fatal(err)
	}
	// Another group shares the compiler, rather than having a copy.
	if err := in.add("programs/two", "other/root/build/cc1"); err != nil {
		t.Fatal(err)
	}
	one, _ := os.Stat("group/root/build/cc1")
	other, _ := os.Stat("other/root/build/cc1")
	if !os.SameFile(one, other) {
		t.Error("groups have a copy each")
	}
	for name, contents := range map[string]string{"cc1": "compiler", "as": "#!/bin/sh"} {
		if data, err := os.ReadFile("group/root/build/" + name); err != nil || string(data) != contents {
			t.Errorf("%s has %q: %v", name, data, err)
		}
	}
}
