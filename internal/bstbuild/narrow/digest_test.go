package narrow

import (
	"os"
	"testing"
)

func TestDigest(t *testing.T) {
	digest := func(change func(root string) error) string {
		t.Helper()
		root := t.TempDir()
		write(t, root, map[string]string{"a.c": "code", "d/b.c": ""})
		if err := os.Symlink("a.c", root+"/link"); err != nil {
			t.Fatal(err)
		}
		if err := change(root); err != nil {
			t.Fatal(err)
		}
		result, err := Digest(root)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	original := digest(func(string) error { return nil })
	if again := digest(func(root string) error { return os.Chmod(root+"/a.c", 0o600) }); again != original {
		t.Error("it depends on permissions that don't matter")
	}
	for name, change := range map[string]func(root string) error{
		"contents":   func(root string) error { return os.WriteFile(root+"/a.c", []byte("edit"), 0o644) },
		"executable": func(root string) error { return os.Chmod(root+"/a.c", 0o755) },
		"name":       func(root string) error { return os.Rename(root+"/a.c", root+"/c.c") },
		"directory":  func(root string) error { return os.Mkdir(root+"/empty", 0o755) },
		"link": func(root string) error {
			return os.Remove(root + "/link")
		},
	} {
		if digest(change) == original {
			t.Errorf("no difference after a change of %s", name)
		}
	}
}
