package lower

import (
	"reflect"
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/ir"
)

// A target that has both the build directory and one of its subdirectories as
// include directories needs both, whichever order the map has them in.
func TestConfigureFileConsumerGetsAllIncludeDirs(t *testing.T) {
	want := &ir.Target{
		Hdrs:     []string{"lib/includes/x/version.h"},
		Tags:     []string{"has-cmake-codegen"},
		Includes: []string{"lib", "lib/includes"},
	}
	for range 50 {
		got := &ir.Target{}
		attributeConfigureFileConsumers(got, targetLowerCtx{
			configureFiles: []configureFileOut{{RelOutput: "lib/includes/x/version.h"}},
		}, map[string]bool{"lib": true, "lib/includes": true, "other": true})
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	}
}
