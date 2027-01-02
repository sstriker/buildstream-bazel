package files

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestDifferent(t *testing.T) {
	root := t.TempDir()
	for name, contents := range map[string]string{
		"first/same": "1", "second/same": "1",
		"first/d/changed": "1", "second/d/changed": "2",
		"first/empty": "", "second/added": "",
	} {
		full := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range map[string]string{"first/link": "same", "second/link": "added"} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	for second, expected := range map[string][]string{
		"first":  nil,
		"second": {"added", "d/changed", "empty", "link"},
		"none":   {"d/changed", "empty", "link", "same"},
	} {
		found, err := Different(root+"/first", root+"/"+second)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(found, expected) {
			t.Errorf("%s: %q", second, found)
		}
	}
}
