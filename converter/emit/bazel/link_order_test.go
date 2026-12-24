package bazel_test

import (
	"strings"
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/emit/bazel"
	"github.com/sstriker/buildstream-bazel/converter/ir"
)

// The objects of LLVM's obj.LLVMTableGenBasic use LLVMSupport without
// depending on it, so they need to be linked first.
func TestEmit_ObjectsBeforeArchives(t *testing.T) {
	emit := func(sub map[string]string, deps ...string) string {
		pkg := &ir.Package{
			Name:        "p",
			SubPackages: sub,
			Targets: []ir.Target{
				{Name: "tblgen", Kind: ir.KindCCBinary, Srcs: []string{"tblgen.cc"}, Deps: deps},
				{Name: "aheaders", Kind: ir.KindCCLibrary, Hdrs: []string{"a.h"}},
				{Name: "support", Kind: ir.KindCCLibrary, Srcs: []string{"lib/support.cc"}, Linkstatic: true},
				{Name: "tblgen_objects", Kind: ir.KindCCLibrary, Srcs: []string{"utils/objects.cc"}, Alwayslink: true},
			},
		}
		if sub == nil {
			body, err := bazel.Emit(pkg)
			if err != nil {
				t.Fatal(err)
			}
			return sliceRule(string(body), "tblgen")
		}
		tree, err := bazel.EmitSplit(pkg, bazel.Options{BazelPackagePath: "elements/p"})
		if err != nil {
			t.Fatal(err)
		}
		return sliceRule(string(tree[""]), "tblgen")
	}
	for name, sub := range map[string]map[string]string{
		"monolithic": nil,
		"split":      {"support": "lib", "tblgen_objects": "utils"},
	} {
		t.Run(name, func(t *testing.T) {
			body := emit(sub, ":support", ":aheaders", ":tblgen_objects")
			objects, support := strings.Index(body, ":tblgen_objects"), strings.Index(body, ":support")
			if objects < 0 || support < objects || !strings.Contains(body, "do not sort") {
				t.Errorf("objects should come first, and stay there:\n%s", body)
			}
			// Headers before the objects don't matter.
			if body := emit(sub, ":aheaders", ":tblgen_objects"); strings.Contains(body, "do not sort") {
				t.Errorf("deps should be sorted as usual:\n%s", body)
			}
		})
	}
}
