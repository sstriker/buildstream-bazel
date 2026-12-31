package unitbuild

import (
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/units"
)

func TestCorrectRecord(t *testing.T) {
	t.Chdir(t.TempDir())
	write(t, "objects/one", "hello")
	l := &linker{
		index:   &units.Index{Installed: map[string]units.Installed{"usr/lib/python/x/_x.so": {Input: &units.Input{Recipes: []string{"one"}}}}},
		created: map[string]string{"one": "objects/one"},
	}
	got, err := l.correctRecord("usr/lib/python", []byte("x/__init__.py,sha256=abc,3\nx/_x.so,sha256=placeholder,9\r\n\"x/a,b\",,\nx.dist-info/RECORD,,\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := "x/__init__.py,sha256=abc,3\nx/_x.so,sha256=LPJNul-wow4m6DsqxbninhsWHlwfp0JecwQzYpOLmCQ,5\r\n\"x/a,b\",,\nx.dist-info/RECORD,,\n"
	if string(got) != want {
		t.Errorf("got %q", got)
	}
}
