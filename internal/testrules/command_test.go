package testrules

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/ir"
)

func TestAddCommands(t *testing.T) {
	source := t.TempDir()
	for _, name := range []string{"t/run.sh", "t/in.txt", "top.sh", "data/x"} {
		name = filepath.Join(source, name)
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pkg := &ir.Package{Targets: []ir.Target{{Name: "tool", Kind: ir.KindCCBinary}, {Name: "run", Kind: ir.KindCCLibrary}}}
	paths := Paths{Source: source, Build: source + "/b", Outputs: map[string]string{"src/tool": ":tool", "gen.txt": "gen.txt"}}
	keep := map[string]bool{}
	rules := AddCommands(pkg, []Command{
		{Name: "run", Arguments: []string{source + "/t/run.sh", "--tool=" + source + "/b/src/tool", "a b"}, Env: map[string]string{"DATA": source + "/data"}, Data: []string{"gen.txt"}, Tags: []string{"slow"}},
		{Name: "a / b", Arguments: []string{"python3", "-c", "pass"}, Directory: source + "/t", MustFail: true},
	}, paths, keep)
	if len(rules) != 2 || rules[0].Name != "run_test" || rules[1].Name != "a_b" || !keep["tool"] {
		t.Fatalf("rules = %v, keep = %v", rules, keep)
	}
	attributes := func(rule ir.Target) map[string]any {
		result := map[string]any{}
		for _, a := range rule.NativeRule.Attrs {
			switch {
			case a.Glob != nil:
				result[a.Name] = a.Glob.Include
			case a.Dict != nil:
				result[a.Name] = a.Dict
			case a.List != nil:
				result[a.Name] = a.List
			default:
				result[a.Name] = a.Str + a.Ident
			}
		}
		return result
	}
	if got, want := attributes(rules[0]), map[string]any{
		"command": "@TREE@/t/run.sh --tool=@TREE@/b/src/tool 'a b'", "directory": "b", "root": "@TREE@", "skippable": "True",
		"env": map[string]string{"DATA": "@TREE@/data"}, "programs": map[string]string{":tool": "b/src/tool", "gen.txt": "b/gen.txt"},
		"data": []string{"data/**", "t/**"}, "tags": []string{"slow"},
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if got, want := attributes(rules[1]), map[string]any{
		"command": "python3 -c pass", "directory": "t", "must_fail": "True", "skippable": "True", "data": []string{"t/**"},
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if !Matches("*", "top.sh") || Matches("*", "t/run.sh") || !Matches("t/**", "t/a/b") || Matches("t/**", "t/a.c") {
		t.Error("patterns match other files")
	}
}
