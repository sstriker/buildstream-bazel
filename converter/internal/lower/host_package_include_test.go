package lower

import (
	"slices"
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/ir"
)

type fakeUmbrellas map[string]string

func (f fakeUmbrellas) UmbrellaForIncludeDir(dir string) string { return f[dir] }

func TestRecordOutOfTreeInclude(t *testing.T) {
	imports := fakeUmbrellas{"/usr/include/mapped": "//mapped"}
	for _, tc := range []struct {
		dir  string
		want ir.Target
	}{
		{"/usr/include/dbus-1.0", ir.Target{Copts: []string{"-isystem/usr/include/dbus-1.0"}}},
		{"/usr/include/libdrm/", ir.Target{Copts: []string{"-isystem/usr/include/libdrm"}}},
		{"/usr/lib/x86_64-linux-gnu/dbus-1.0/include", ir.Target{
			Copts: []string{"-isystem/usr/lib/x86_64-linux-gnu/dbus-1.0/include"}}},
		{"/usr/include", ir.Target{}},
		{"/usr/include/x86_64-linux-gnu", ir.Target{}},
		{"/usr/lib/gcc/x86_64-linux-gnu/13/include", ir.Target{}},
		{"/usr/lib/llvm-18/lib/clang/18/include", ir.Target{}},
		{"/opt/vendor/include", ir.Target{}},
		{"/usr/include/mapped", ir.Target{Deps: []string{"//mapped"}}},
		{"/tmp/prefix/usr/include/other", ir.Target{
			Tags: []string{"cmake-elided-prefix-include=usr/include/other"}}},
	} {
		var got ir.Target
		for range 2 { // The second one is a duplicate.
			recordOutOfTreeInclude(&got, tc.dir, "/tmp/prefix", imports)
		}
		if !slices.Equal(got.Copts, tc.want.Copts) || !slices.Equal(got.Deps, tc.want.Deps) || !slices.Equal(got.Tags, tc.want.Tags) {
			t.Errorf("%s: got copts %v, deps %v, tags %v", tc.dir, got.Copts, got.Deps, got.Tags)
		}
	}
}
