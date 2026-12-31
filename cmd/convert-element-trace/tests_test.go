package main

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/ir"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/testrun"
)

func TestBuiltTree_Tests(t *testing.T) {
	f := newBuiltTreeFixture(t, "one.c", "two.c", "tool.c", "bad.c", "one", "two", "tool", "bad", "t/in.txt", "magic/magic.mgc", "data/x")
	sources := t.TempDir()
	for _, name := range []string{"t/in.txt", "data/x"} {
		f.write(filepath.Join(sources, name), "")
	}
	for _, name := range []string{"one", "two", "tool", "bad"} {
		f.run("", "gcc -o "+name+" "+name+".c")
	}
	tree := f.tree()
	run := func(program string, onlyTest bool, args ...string) testrun.Run {
		return testrun.Run{Program: filepath.Join(f.root, program), Args: args, Directory: filepath.Join(f.root, "t"), OnlyTest: onlyTest}
	}
	first := run("one", true, "in.txt", "--mode=fast", "--in=in.txt")
	first.Environment = map[string]string{"srcdir": ".", "MAGIC": "../magic/magic", "LIST": "in.txt:../data/x"}
	bad := run("bad", true)
	bad.Unsupported = "it needs to fail"
	tree.tests = []testrun.Run{first, run("two", true, "a"), run("two", true, "b"), run("tool", false), bad, bad, run("missing", true)}
	pkg := tree.convert([]byte(f.trace.String()))
	refused := tree.addTests(pkg, sources)
	if want := []refusal{{"bad", "it needs to fail"}, {"missing", "there is no target for the program"}}; !slices.Equal(refused, want) {
		t.Errorf("refused = %v", refused)
	}
	targets := map[string]ir.Target{}
	kinds := map[ir.Kind][]string{}
	for _, target := range pkg.Targets {
		targets[target.Name] = target
		kinds[target.Kind] = append(kinds[target.Kind], target.Name)
	}
	slices.Sort(kinds[ir.KindCCTest])
	slices.Sort(kinds[ir.KindCCBinary])
	expectList(t, "tests", kinds[ir.KindCCTest], "one", "tool_test", "two_test", "two_test_2")
	// The project installs it, or could do so.
	expectList(t, "programs", kinds[ir.KindCCBinary], "bad", "tool")
	one := targets["one"]
	expectList(t, "args", one.TestArgs, "$(rootpath t/in.txt)", "--mode=fast", "--in=$(rootpath t/in.txt)")
	expectList(t, "env", one.TestEnv, "LIST=$(rootpath t/in.txt):$(rootpath data/x)", "MAGIC="+ir.TestDirectory+"/magic/magic", "srcdir="+ir.TestDirectory+"/t")
	expectList(t, "data", one.TestData, "data/x", "magic/magic.mgc")
	expectList(t, "globs", one.TestDataGlobs, "t/**")
}
