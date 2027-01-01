package lower

import (
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/ir"
)

// Archives that a library is split into may need each other's members.
func TestLinkSplitSubsWhole(t *testing.T) {
	lib := func(name string) ir.Target { return ir.Target{Name: name, Kind: ir.KindCCLibrary} }
	cc := &codegenContext{Subs: []ir.Target{lib("other_c"), lib("x_c"), lib("x_cxx"), {Name: "x_cuda", Kind: ir.KindCudaLibrary}, {Name: "x_test", Kind: ir.KindCCTest}}}
	linkSplitSubsWhole(cc, 1)
	for i, want := range []bool{false, true, true, true, false} {
		if got := cc.Subs[i].Alwayslink; got != want {
			t.Errorf("%s: alwayslink = %v, want %v", cc.Subs[i].Name, got, want)
		}
	}
	cc.Subs[0].Alwayslink, cc.Subs = false, cc.Subs[:1]
	linkSplitSubsWhole(cc, 0)
	if cc.Subs[0].Alwayslink {
		t.Error("a single archive needs no alwayslink")
	}
}
