package lower

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/ir"
)

func TestDeclareNeighborHeaders(t *testing.T) {
	root := t.TempDir()
	for name, contents := range map[string]string{
		"lib/Target.h":     "#include \"Error.h\"\n#include \"llvm/Config.h\"\n",
		"lib/Error.h":      "",
		"lib/Target.cpp":   "#include \"Target.h\"\n",
		"lib/X86/X86.cpp":  "#include \"../Target.h\"\n#include \"X86.h\"\n#include \"../../../outside.h\"\n",
		"lib/X86/X86.h":    "",
		"api/Api.h":        "",
		"api/Api.cpp":      "#include \"Api.h\"\n",
		"tool/main.cpp":    "#include \"../api/Api.h\"\n#include \"../lib/Error.h\"\n#include \"missing.h\"\n",
		"tool/twice.cpp":   "#include \"../lib/Target.h\"\n",
		"include/Config.h": "",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pkg := &ir.Package{Targets: []ir.Target{
		// Its include directory is a private one.
		{Name: "base", Kind: ir.KindCCLibrary, Srcs: []string{"lib/Target.cpp"}, Hdrs: []string{"lib/Target.h", "lib/Error.h"}, Includes: []string{"lib"}, PrivateIncludes: []string{"lib"}},
		{Name: "api", Kind: ir.KindCCLibrary, Srcs: []string{"api/Api.cpp"}, Hdrs: []string{"api/Api.h"}, Includes: []string{"api"}},
		{Name: "x86", Kind: ir.KindCCLibrary, Srcs: []string{"lib/X86/X86.cpp"}, Hdrs: []string{"lib/X86/X86.h"}, Deps: []string{":base"}},
		{Name: "tool", Kind: ir.KindCCBinary, Srcs: []string{"tool/main.cpp"}, Deps: []string{":api", ":base"}},
		// Uses the same include directory, so it gets all headers that are in there.
		{Name: "twice", Kind: ir.KindCCBinary, Srcs: []string{"tool/twice.cpp"}, Copts: []string{"-Ilib"}},
	}}
	declareNeighborHeaders(pkg, root, nil)

	got := map[string][]string{}
	for _, target := range pkg.Targets {
		if len(target.TextualHdrs) > 0 {
			got[target.Name] = target.TextualHdrs
		}
	}
	want := map[string][]string{
		"x86":               {"lib/Error.h", "lib/Target.h"},
		"tool_textual_srcs": {"lib/Error.h"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("headers: got %v; want %v", got, want)
	}
	if deps := pkg.Targets[3].Deps; !reflect.DeepEqual(deps, []string{":api", ":base", ":tool_textual_srcs"}) {
		t.Errorf("deps of tool: got %v", deps)
	}
	if want := []string{"lib/X86/X86.cpp", "lib/Target.h", "tool/main.cpp"}; !reflect.DeepEqual(pkg.SourceByteReads, want) {
		t.Errorf("reads: got %v; want %v", pkg.SourceByteReads, want)
	}
}
