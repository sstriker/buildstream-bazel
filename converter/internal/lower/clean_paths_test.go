package lower

import (
	"slices"
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/ir"
)

func TestCleanSourcePaths(t *testing.T) {
	pkg := &ir.Package{Targets: []ir.Target{{
		Name:       "gen",
		Kind:       ir.KindGenrule,
		Srcs:       []string{"a/b/../gen.py", "a/gen.py", "a/in.txt", "//x/../y:z"},
		GenruleCmd: "python3 $(location a/b/../gen.py) $(location a/in.txt)",
	}}}
	cleanSourcePaths(pkg)
	got := pkg.Targets[0]
	if want := []string{"a/gen.py", "a/in.txt", "//x/../y:z"}; !slices.Equal(got.Srcs, want) {
		t.Errorf("Srcs = %v, want %v", got.Srcs, want)
	}
	if want := "python3 $(location a/gen.py) $(location a/in.txt)"; got.GenruleCmd != want {
		t.Errorf("GenruleCmd = %q, want %q", got.GenruleCmd, want)
	}
}
