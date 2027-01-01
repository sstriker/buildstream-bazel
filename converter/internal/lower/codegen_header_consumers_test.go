package lower

import (
	"reflect"
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/internal/fileapi"
	"github.com/sstriker/buildstream-bazel/converter/internal/ninja"
	"github.com/sstriker/buildstream-bazel/converter/ir"
)

// A target that is split, as its sources have different flags, has parts that compile these.
// So the parts need the generated headers as well.
func TestResolveCodegenHeaderConsumers_SplitTarget(t *testing.T) {
	pkg := &ir.Package{}
	g := &ninja.Graph{Builds: []*ninja.Build{
		{Outputs: []string{"protos"}, Rule: "phony", Inputs: []string{"protos/a.pb.h"}},
		{Outputs: []string{"protos/a.pb.h"}, Rule: "CUSTOM_COMMAND"},
	}}
	cc := &codegenContext{
		OutToGenrule: map[string]string{"protos/a.pb.h": "gen_a"},
		SubParent:    map[string]string{"common_cxx_0": "common", "other_c": "other"},
	}
	resolveCodegenHeaderConsumers(pkg, g, nil, cc,
		map[string][]fileapi.TargetDependency{"common": {{Id: "protos::@"}}},
		map[string]bool{"protos::@": true}, map[string]string{"protos::@": "protos"}, nil)
	want := map[string][]string{
		"common":       {"protos/a.pb.h"},
		"common_cxx_0": {"protos/a.pb.h"},
	}
	if !reflect.DeepEqual(pkg.CodegenHeaderConsumers, want) {
		t.Errorf("got %v, want %v", pkg.CodegenHeaderConsumers, want)
	}
}
