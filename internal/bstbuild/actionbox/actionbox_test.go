package actionbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/sandbox"
)

// Images don't necessarily have /proc and the like, and commands share a sandbox.
func TestConcurrentCommands(t *testing.T) {
	if !sandbox.Available() {
		t.Skip("needs namespaces")
	}
	root := t.TempDir()
	if err := os.MkdirAll(root+"/base/files/usr/bin", 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"tree.json", "public.json"} {
		if err := os.WriteFile(root+"/base/"+name, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// It has to be static, as the sandbox has nothing else.
	if err := os.WriteFile(root+"/main.go", []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	build := exec.Command("go", "build", "-o", root+"/base/files/usr/bin/true", root+"/main.go")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	s := &Sandbox{
		Layout:    []bstbuild.Location{{Directory: "/", Elements: []string{"base.bst"}}},
		Artifacts: map[string]string{"base.bst": "base"},
	}
	tree, err := s.Stage(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"proc", "dev", "tmp"} {
		if info, err := os.Stat(filepath.Join(tree.Root, name)); err != nil || !info.IsDir() {
			t.Errorf("the sandbox has no /%s", name)
		}
	}
	var group sync.WaitGroup
	for range 16 {
		temporary := t.TempDir()
		group.Go(func() {
			command := sandbox.Command{Arguments: []string{"true"}, Directory: "/", Environment: map[string]string{"PATH": "/usr/bin"}, Output: os.Stderr}
			if err := Run(tree, "", temporary, command); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
}
