package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// The example has what this program writes, so that changes show up in reviews.
// To update it, run the command that ../../README.md has.
func TestExample(t *testing.T) {
	workspace := t.TempDir()
	if err := os.CopyFS(workspace, os.DirFS("../../example")); err != nil {
		t.Fatal(err)
	}
	generated := []string{"app/BUILD.bazel", "app/Dockerfile.MODULE.bazel"}
	for _, name := range generated {
		if err := os.Remove(filepath.Join(workspace, name)); err != nil {
			t.Fatal(err)
		}
	}
	// The lock file has everything, so this doesn't use the network.
	err := convert(context.Background(), options{
		architecture: "amd64",
		dockerfile:   filepath.Join(workspace, "app/Dockerfile"),
		name:         "greeter",
		workspace:    workspace,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range generated {
		got, err := os.ReadFile(filepath.Join(workspace, name))
		if err != nil {
			t.Fatal(err)
		}
		want, err := os.ReadFile(filepath.Join("../../example", name))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Errorf("%s is not up to date", name)
		}
	}
}

func TestReplaceKeepsOtherFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "BUILD.bazel")
	if err := os.WriteFile(path, []byte("# Mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := replace(path, "Dockerfile", nil); err == nil {
		t.Error("Replaced a file that something else created")
	}
}
