package testrules

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/ir"
)

// project returns paths of one with some files.
func project(t *testing.T, names ...string) Paths {
	t.Helper()
	root := t.TempDir()
	for _, name := range names {
		full := filepath.Join(root, "src", name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return Paths{Source: root + "/src", Build: root + "/build", Outputs: map[string]string{"t/a": ":a", "t/b": ":b"}}
}

func binary(name string) ir.Target {
	return ir.Target{Name: name, Kind: ir.KindCCBinary, Srcs: []string{name + ".c"}, Deps: []string{":lib"}, LinkOpts: []string{"-lm"}}
}

func names(pkg *ir.Package) string {
	var result []string
	for _, t := range pkg.Targets {
		kind := map[ir.Kind]string{ir.KindCCBinary: "binary", ir.KindCCLibrary: "library", ir.KindCCTest: "test"}[t.Kind]
		result = append(result, kind+" "+t.Name)
	}
	return strings.Join(result, ", ")
}

func TestAdd(t *testing.T) {
	for _, c := range []struct {
		name  string
		tests []Test
		keep  map[string]bool
		want  string
	}{
		{"none", nil, nil, "binary a, binary b"},
		{"single", []Test{{Name: "first", Program: "a"}}, nil, "test a, binary b"},
		{"installed", []Test{{Name: "a", Program: "a"}}, map[string]bool{"a": true}, "library a_code, binary a, test a_test, binary b"},
		{"several", []Test{{Name: "one / two", Program: "a"}, {Name: "b", Program: "a"}}, nil, "library a_code, test one_/_two, test b_test, binary b"},
		{"used by another", []Test{{Name: "x", Program: "a"}, {Name: "y", Program: "b", Args: []string{"t/a"}}}, nil, "library a_code, binary a, test x, test b"},
	} {
		pkg := &ir.Package{Targets: []ir.Target{binary("a"), binary("b")}}
		Add(pkg, c.tests, project(t), c.keep)
		if got := names(pkg); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

// TestAdd_SharedCode is about not compiling the sources for each test.
func TestAdd_SharedCode(t *testing.T) {
	pkg := &ir.Package{Targets: []ir.Target{binary("a")}}
	Add(pkg, []Test{{Name: "one", Program: "a"}, {Name: "two", Program: "a"}}, project(t), nil)
	code, test := pkg.Targets[0], pkg.Targets[1]
	if !slices.Equal(code.Srcs, []string{"a.c"}) || !code.Alwayslink || len(code.LinkOpts) > 0 {
		t.Errorf("unexpected library: %+v", code)
	}
	if len(test.Srcs) > 0 || !slices.Equal(test.Deps, []string{":a_code"}) || !slices.Equal(test.LinkOpts, []string{"-lm"}) {
		t.Errorf("unexpected test: %+v", test)
	}
}

func TestTranslate(t *testing.T) {
	paths := project(t, "t/data/in.txt", "t/code.c", "other/x.c")
	for _, c := range []struct{ value, want, data, globs string }{
		{"plain", "plain", "", ""},
		{"costs $5", "'costs $$5'", "", ""},
		{"it's", `'it'\''s'`, "", ""},
		{"", "''", "", ""},
		{"@S@/t/data/in.txt", "$(rootpath t/data/in.txt)", "t/data/in.txt", ""},
		{"@B@/../src/t/data/in.txt", "$(rootpath t/data/in.txt)", "t/data/in.txt", ""},
		{"--srcdir=@S@/t", "--srcdir=\x01/t", "", "t/**"},
		{"-I@S@", "-I\x01", "", "**"},
		{"@S@/other:@S@/t", "\x01/other:\x01/t", "", "t/**"},
		{"@B@/t/b", "$(rootpath :b)", ":b", ""},
		{"t/b", "$(rootpath :b)", ":b", ""},
		{"@B@/t/log", "\x01/t/log", "", ""},
		{"@S@-more/x", "@S@-more/x", "", ""},
		{"/x@S@/t", "\x02", "", ""},
	} {
		expand := strings.NewReplacer("@S@", paths.Source, "@B@", paths.Build)
		if c.want == "\x02" {
			c.want = c.value
		}
		got := paths.rule(binary("a"), Test{Args: []string{expand.Replace(c.value)}})
		if got.TestArgs[0] != expand.Replace(c.want) || strings.Join(got.TestData, " ") != c.data || strings.Join(got.TestDataGlobs, " ") != c.globs {
			t.Errorf("%s: got %q, data %q, patterns %q", c.value, got.TestArgs[0], got.TestData, got.TestDataGlobs)
		}
	}
}

// TestRule_Data is about not having a file twice, which Bazel refuses.
func TestRule_Data(t *testing.T) {
	paths := project(t, "t/data/in.txt", "t/code.c")
	got := paths.rule(binary("a"), Test{
		Args: []string{paths.Source + "/t/data/in.txt", paths.Source + "/t/code.c"},
		Env:  map[string]string{"SRCDIR": paths.Source + "/t"},
	})
	if !slices.Equal(got.TestData, []string{"t/code.c"}) || !slices.Equal(got.TestDataGlobs, []string{"t/**"}) {
		t.Errorf("got data %q, patterns %q", got.TestData, got.TestDataGlobs)
	}
	if !slices.Equal(got.TestEnv, []string{"SRCDIR=\x01/t"}) {
		t.Errorf("got %q", got.TestEnv)
	}
}
