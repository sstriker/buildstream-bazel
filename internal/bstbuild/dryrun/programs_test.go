package dryrun

import (
	"os"
	"slices"
	"testing"
)

func TestInspectorDirectories(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"/usr/bin", "/usr/x-linux/bin", "/cross/bin", "/cross/x-linux/bin", "/build/bin", "/build/tools/bin", "/usr/lib/x/bin"} {
		if err := os.MkdirAll(root+name, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("usr/bin", root+"/bin"); err != nil {
		t.Fatal(err)
	}
	// Next to a link to the same directory.
	if err := os.Symlink("../usr/bin", root+"/cross/also"); err != nil {
		t.Fatal(err)
	}
	got, err := inspectorDirectories(root, "/build")
	if err != nil {
		t.Fatal(err)
	}
	if expected := []string{"cross/bin", "cross/x-linux/bin", "usr/bin", "usr/x-linux/bin"}; !slices.Equal(got, expected) {
		t.Errorf("%q instead of %q", got, expected)
	}
}
