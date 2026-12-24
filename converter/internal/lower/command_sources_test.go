package lower

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/ir"
)

// The shape of SDL's wayland-scanner calls: one command generates the header
// from the .xml. Another one generates the code, and only depends on the header.
func TestSeparatelyGeneratedHeaderAndCode(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "protocols"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "protocols/shell.xml"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	pkg := &ir.Package{Targets: []ir.Target{
		{
			Name: "header", Kind: ir.KindGenrule,
			Srcs:        []string{"protocols/shell.xml"},
			GenruleOuts: []string{"gen/shell-client.h"},
			GenruleCmd:  "scanner client-header elements/x/protocols/shell.xml $(RULEDIR)/gen/shell-client.h",
		},
		{
			Name: "code", Kind: ir.KindGenrule,
			Srcs:        []string{"gen/shell-client.h", "other/config.h"},
			GenruleOuts: []string{"gen/shell.c"},
			GenruleCmd:  "scanner private-code elements/x/protocols/shell.xml elements/x/protocols/missing.xml elements/x/protocols $(RULEDIR)/gen/shell.c",
		},
		{Name: "config", Kind: ir.KindGenrule, GenruleOuts: []string{"other/config.h"}},
		{Name: "lib", Kind: ir.KindCCLibrary, Srcs: []string{"main.c", "gen/shell.c"}},
	}}
	stageSiblingGeneratedHeaders(pkg)
	stageCommandSources(pkg, root, "elements/x")

	if got, want := pkg.Targets[0].Srcs, []string{"protocols/shell.xml"}; !slices.Equal(got, want) {
		t.Errorf("header srcs: got %v, want %v", got, want)
	}
	if got, want := pkg.Targets[1].Srcs, []string{"gen/shell-client.h", "other/config.h", "protocols/shell.xml"}; !slices.Equal(got, want) {
		t.Errorf("code srcs: got %v, want %v", got, want)
	}
	// Headers of other directories are not necessarily what the code includes.
	if got, want := pkg.Targets[3].Srcs, []string{"main.c", "gen/shell.c", "gen/shell-client.h"}; !slices.Equal(got, want) {
		t.Errorf("lib srcs: got %v, want %v", got, want)
	}
	if got, want := pkg.Targets[3].Includes, []string{"gen"}; !slices.Equal(got, want) {
		t.Errorf("lib includes: got %v, want %v", got, want)
	}
}
