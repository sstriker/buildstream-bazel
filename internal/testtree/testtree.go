// Package testtree has directories for tests as maps, of paths to contents.
//
// Contents that start with "-> " are the target of a symlink. A path that ends with a slash is
// an empty directory.
package testtree

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const link = "-> "

// Write creates the files in a directory, and returns that.
func Write(t *testing.T, root string, files map[string]string) string {
	t.Helper()
	for name, content := range files {
		full := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		var err error
		switch target, isLink := strings.CutPrefix(content, link); {
		case strings.HasSuffix(name, "/"):
			err = os.MkdirAll(full, 0o755)
		case isLink:
			err = os.Symlink(target, full)
		default:
			err = os.WriteFile(full, []byte(content), 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// Read returns the files and symlinks of a directory.
func Read(t *testing.T, root string) map[string]string {
	t.Helper()
	result := map[string]string{}
	if err := filepath.WalkDir(root, func(full string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		name, err := filepath.Rel(root, full)
		if err != nil {
			return err
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(full)
			result[name] = link + target
			return err
		}
		data, err := os.ReadFile(full)
		result[name] = string(data)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return result
}
