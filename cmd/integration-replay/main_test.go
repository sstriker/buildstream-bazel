package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestReplay runs a program with a link to this one in its place.
func TestReplay(t *testing.T) {
	directory, bin, root := t.TempDir(), t.TempDir(), t.TempDir()
	if out, err := exec.Command("go", "build", "-o", directory+"/replay", ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v: %s", err, out)
	}
	if err := os.Symlink(directory+"/replay", bin+"/index"); err != nil {
		t.Fatal(err)
	}
	plan := `[{"tool": "other", "arguments": ["a"], "cwd": "ROOT", "files": ["/nonexistent/x"], "directories": []},
		{"tool": "index", "arguments": ["a"], "cwd": "ROOT", "files": ["ROOT/new/one", "ROOT/two"], "directories": ["ROOT/d"]}]`
	for path, body := range map[string]string{
		bin + "/index.actual":    "#!/bin/sh\necho actual \"$@\"\n",
		directory + "/marker":    "Contents of ",
		directory + "/plan.json": strings.ReplaceAll(plan, "ROOT", root),
		root + "/artifact":       "original",
	} {
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// This shouldn't change the original.
	if err := os.Link(root+"/artifact", root+"/two"); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ cwd, argument, want string }{
		{root, "a", ""},
		{root, "b", "actual b\n"},
		{bin, "a", "actual a\n"},
	} {
		cmd := exec.Command(bin+"/index", test.argument)
		cmd.Dir = test.cwd
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != test.want {
			t.Errorf("%s in %s: got %q, %v, want %q", test.argument, test.cwd, out, err, test.want)
		}
	}
	for path, want := range map[string]string{
		root + "/artifact":         "original",
		root + "/new/one":          "Contents of integration:index\n" + root + "/new/one\n",
		root + "/two":              "Contents of integration:index\n" + root + "/two\n",
		directory + "/integration": `{"files":["` + root + `/new/one","` + root + "/two\"]}\n",
	} {
		if body, err := os.ReadFile(path); err != nil || string(body) != want {
			t.Errorf("%s: got %q, want %q, %v", filepath.Base(path), body, want, err)
		}
	}
	if info, err := os.Stat(root + "/d"); err != nil || !info.IsDir() {
		t.Errorf("no directory: %v", err)
	}
}
