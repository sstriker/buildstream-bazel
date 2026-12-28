package builddir

import (
	"os"
	"testing"
)

func TestMake(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	make := func(sourceRoot string) string {
		dir, err := Make("build", sourceRoot)
		if err != nil {
			t.Fatal(err)
		}
		return dir
	}
	first := make("/a")
	if other := make("/a"); other == first {
		t.Errorf("two conversions use %s at once", first)
	}
	if other := make("/b"); other == first {
		t.Errorf("two projects use %s", first)
	}
	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	if again := make("/a"); again != first {
		t.Errorf("got %s, and %s the next time", first, again)
	}
}
