package lower

import (
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/internal/fileapi"
	"github.com/sstriker/buildstream-bazel/converter/internal/ninja"
)

// TestSharedLibName covers the name of the .so under faithful-SHARED emit: the one that CMake
// gives it. What it's linked from is linkstatic, so that doesn't get a lib<name>.so as well.
func TestSharedLibName(t *testing.T) {
	reply := func(typ, nameOnDisk string) *fileapi.Reply {
		const id = "lib::@"
		return &fileapi.Reply{
			Targets: map[string]fileapi.Target{id: {
				Name:       "lib",
				Type:       typ,
				NameOnDisk: nameOnDisk,
				Link:       &fileapi.TargetLink{Language: "C"},
			}},
			Codemodel: fileapi.Codemodel{
				Configurations: []fileapi.Configuration{{
					Name:    "Release",
					Targets: []fileapi.ConfigTargetRef{{Id: id, Name: "lib"}},
				}},
			},
		}
	}

	cases := []struct {
		name       string
		targetType string
		nameOnDisk string
		want       string
	}{
		{"module unversioned keeps exact name", "MODULE_LIBRARY", "liblib.so", "liblib.so"},
		{"shared unversioned keeps exact name", "SHARED_LIBRARY", "liblib.so", "liblib.so"},
		{"shared versioned keeps cmake name", "SHARED_LIBRARY", "liblib.so.2.3", "liblib.so.2.3"},
		{"module versioned keeps cmake name", "MODULE_LIBRARY", "liblib.so.2", "liblib.so.2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pkg, err := ToIR(reply(tc.targetType, tc.nameOnDisk), &ninja.Graph{}, Options{EmitSharedLibraries: true})
			if err != nil {
				t.Fatalf("ToIR: %v", err)
			}
			got := findTarget(pkg, "lib")
			if got == nil {
				t.Fatal("lib not in pkg.Targets")
			}
			if got.SharedLibName != tc.want {
				t.Errorf("SharedLibName = %q, want %q", got.SharedLibName, tc.want)
			}
			if !got.Linkstatic {
				t.Error("the target that the .so is linked from isn't linkstatic")
			}
		})
	}
}
