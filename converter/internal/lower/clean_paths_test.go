package lower

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/ir"
)

func TestCleanSourcePaths(t *testing.T) {
	pkg := &ir.Package{Targets: []ir.Target{{
		Name:       "gen",
		Kind:       ir.KindGenrule,
		Srcs:       []string{"a/b/../gen.py", "a/gen.py", "a//in.txt", "//x/../y:z", "@r//x:y"},
		GenruleCmd: "python3 $(location a/b/../gen.py) $(location a//in.txt) -I a/ a//in.txt",
	}}}
	cleanSourcePaths(pkg)
	got := pkg.Targets[0]
	if want := []string{"a/gen.py", "a/in.txt", "//x/../y:z", "@r//x:y"}; !slices.Equal(got.Srcs, want) {
		t.Errorf("Srcs = %v, want %v", got.Srcs, want)
	}
	if want := "python3 $(location a/gen.py) $(location a/in.txt) -I a/ a/in.txt"; got.GenruleCmd != want {
		t.Errorf("GenruleCmd = %q, want %q", got.GenruleCmd, want)
	}
}

func TestAddProtoImports(t *testing.T) {
	root := t.TempDir()
	for name, content := range map[string]string{
		"protos/a.proto":     "import \"x/b.proto\";\nimport \"google/protobuf/any.proto\";\n",
		"protos/x/b.proto":   "import public \"x/c.proto\";\n",
		"protos/x/c.proto":   "",
		"other/x/b.proto":    "",
		"protos/unused.json": "",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pkg := &ir.Package{Targets: []ir.Target{{Kind: ir.KindGenrule, Srcs: []string{"protos/a.proto"}, GenruleCmd: "protoc --cpp_out=$(RULEDIR)"}}}
	addProtoImports(pkg, root)
	if want := []string{"protos/a.proto", "protos/x/b.proto", "protos/x/c.proto"}; !slices.Equal(pkg.Targets[0].Srcs, want) {
		t.Errorf("Srcs = %q, want %q", pkg.Targets[0].Srcs, want)
	}
}

func TestAnchorGenruleOutputDirFlags_Ancestor(t *testing.T) {
	got := anchorGenruleOutputDirFlags("protoc --cpp_out=protos/ protos/x/a.proto", []string{"protos/x/a.pb.h"})
	if want := "protoc --cpp_out=$(RULEDIR)/protos protos/x/a.proto"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestAnchorGenruleOutputDirFlags_Parameters(t *testing.T) {
	got := anchorGenruleOutputDirFlags("protoc --grpc_out=generate_mock_code=true:protos protos/a.proto", []string{"protos/a.grpc.pb.h"})
	if want := "protoc --grpc_out=generate_mock_code=true:$(RULEDIR)/protos protos/a.proto"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
