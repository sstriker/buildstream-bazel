package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/ir"
)

// project writes files of a source tree, with its build directory in b.
func project(t *testing.T, files map[string]string) LowerOptions {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		content = strings.ReplaceAll(content, "ROOT", root)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return LowerOptions{SourceRoot: root, BuildDir: filepath.Join(root, "b")}
}

const customRule = "rule CUSTOM_COMMAND\n command = $COMMAND\n description = $DESC\n\n"

func compiled(name, kind string, opts LowerOptions, generated ...string) Target {
	t := Target{Name: name, ID: name + "@" + kind[:3], Type: kind, Filename: []string{opts.BuildDir + "/lib" + name + ".so"}, Installed: true}
	source := TargetSource{Language: "c", Compiler: []string{"cc"}, Parameters: []string{"-I" + opts.BuildDir}, Sources: []string{opts.SourceRoot + "/main.c"}}
	for _, path := range generated {
		source.GeneratedSources = append(source.GeneratedSources, filepath.Join(opts.BuildDir, path))
	}
	t.TargetSources = []TargetSource{source}
	return t
}

func custom(name string, opts LowerOptions, command []string, out string) Target {
	return Target{
		Name: name, ID: name + "@cus", Type: "custom", Filename: []string{filepath.Join(opts.BuildDir, out)},
		TargetSources: []TargetSource{{Language: "unknown", Compiler: command}},
	}
}

func rules(pkg *ir.Package) map[string]ir.Target {
	result := map[string]ir.Target{}
	for _, t := range pkg.Targets {
		result[t.Name] = t
	}
	return result
}

func TestLower_CommandOfNinja(t *testing.T) {
	opts := project(t, map[string]string{
		"main.c":         "#include \"names.h\"\n",
		"tools/names.py": "from helper import x\n",
		"tools/lib.py":   "",
		"data/a.txt":     "",
		"b/build.ninja": customRule + "build names.h: CUSTOM_COMMAND ../data/a.txt | ROOT/tools/names.py\n" +
			" COMMAND = /usr/bin/meson --internal exe --capture names.h -- /usr/bin/python3 ROOT/b/../tools/names.py ../data/a.txt '--price=$$5 x'\n",
	})
	pkg, report, err := LowerWithReport(&Introspect{Targets: []Target{
		custom("names", opts, []string{"python3", opts.SourceRoot + "/tools/names.py"}, "names.h"),
		compiled("a", "shared library", opts),
	}}, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Refused) > 0 || report.libraries["a"] != "a" {
		t.Errorf("report = %+v", report)
	}
	names := rules(pkg)["names"]
	if want := []string{":scripts_tools", "data/a.txt"}; !slices.Equal(names.Srcs, want) {
		t.Errorf("Srcs = %v, want %v", names.Srcs, want)
	}
	if got, want := rules(pkg)["scripts_tools"].Srcs, []string{"tools/lib.py", "tools/names.py"}; !slices.Equal(got, want) {
		t.Errorf("scripts = %v, want %v", got, want)
	}
	want := `cd "$$src/_build" && /usr/bin/python3 "$$src"/tools/names.py ../data/a.txt '--price=$$5 x' > names.h && cp `
	if !strings.Contains(names.GenruleCmd, want) {
		t.Errorf("GenruleCmd = %s, want it to have %s", names.GenruleCmd, want)
	}
	if strings.Contains(names.GenruleCmd, opts.SourceRoot) {
		t.Errorf("GenruleCmd refers to the source directory of the conversion: %s", names.GenruleCmd)
	}
	if hdrs := rules(pkg)["a"].Hdrs; !slices.Equal(hdrs, []string{"names.h"}) {
		t.Errorf("Hdrs = %v", hdrs)
	}
}

func TestLower_Generator(t *testing.T) {
	opts := project(t, map[string]string{
		"main.c":    "#include \"parser.h\"\n",
		"types.h":   "",
		"parser.y":  "#include \"types.h\"\n",
		"b/x":       "",
		"b/README":  "",
		"tools/gen": "",
		"b/build.ninja": customRule + "build liba.so.p/parser.c liba.so.p/parser.h: CUSTOM_COMMAND ../parser.y\n" +
			" COMMAND = /usr/bin/bison ../parser.y -o liba.so.p/parser.c\n",
	})
	library := compiled("a", "shared library", opts, "liba.so.p/parser.c")
	library.TargetSources[0].Parameters = []string{"-I" + opts.BuildDir + "/liba.so.p", "-I" + opts.SourceRoot}
	pkg, err := Lower(&Introspect{Targets: []Target{library}}, opts)
	if err != nil {
		t.Fatal(err)
	}
	generate := rules(pkg)["generate_liba.so.p_parser.c"]
	if want := []string{"liba.so.p/parser.c", "liba.so.p/parser.h"}; !slices.Equal(generate.GenruleOuts, want) {
		t.Errorf("GenruleOuts = %v, want %v", generate.GenruleOuts, want)
	}
	a := rules(pkg)["a"]
	if want := []string{"liba.so.p/parser.c", "main.c"}; !slices.Equal(sorted(a.Srcs), want) {
		t.Errorf("Srcs = %v, want %v", a.Srcs, want)
	}
	if want := []string{"liba.so.p/parser.h", "types.h"}; !slices.Equal(sorted(a.Hdrs), want) {
		t.Errorf("Hdrs = %v, want %v", a.Hdrs, want)
	}
}

func sorted(items []string) []string { return slices.Sorted(slices.Values(items)) }

// A command with a pipe can't be converted. It depends on who uses its
// output whether that matters.
func TestLower_RefusedCustomTargets(t *testing.T) {
	for source, needed := range map[string]bool{"": false, "#include \"derived.h\"\n": true} {
		opts := project(t, map[string]string{
			"main.c": source,
			"b/build.ninja": customRule + "build symbols: CUSTOM_COMMAND liba.so\n COMMAND = nm liba.so | sort\n" +
				"build derived.h: CUSTOM_COMMAND symbols\n COMMAND = sort ./symbols -o derived.h\n",
		})
		_, report, err := LowerWithReport(&Introspect{Targets: []Target{
			compiled("a", "shared library", opts),
			custom("symbols", opts, nil, "symbols"),
			custom("derived", opts, nil, "derived.h"),
		}}, opts)
		if needed {
			if err == nil {
				t.Error("no failure, although a library needs the output")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if len(report.Refused) != 2 {
			t.Errorf("Refused = %+v, want both targets", report.Refused)
		}
	}
}

func TestLower_NamesOfTargets(t *testing.T) {
	opts := project(t, map[string]string{"main.c": "", "b/build.ninja": customRule})
	sub := "sub"
	inSubproject := compiled("a", "static library", opts)
	inSubproject.Subproject, inSubproject.ID, inSubproject.DefinedIn = &sub, "sub@@a@sta", "sub/meson.build"
	inSubproject.Filename = []string{opts.BuildDir + "/subprojects/sub/liba.a"}
	program := compiled("a", "executable", opts)
	program.Filename = []string{opts.BuildDir + "/src/a"}
	static := compiled("a", "static library", opts)
	static.Filename = []string{opts.BuildDir + "/liba.a"}
	module := compiled("m", "shared module", opts)
	pkg, err := Lower(&Introspect{Targets: []Target{
		inSubproject, compiled("a", "shared library", opts), static, program, module, {Name: "all", ID: "all@run", Type: "alias"},
	}}, opts)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, target := range pkg.Targets {
		names = append(names, target.Name)
	}
	if want := []string{"a", "src_a", "m", "liba.a"}; !slices.Equal(names, want) {
		t.Errorf("names = %v, want %v", names, want)
	}
	if !rules(pkg)["m"].Alwayslink {
		t.Error("a module's symbols are for programs that load it")
	}
}

func TestSplitWords(t *testing.T) {
	got, err := splitWords(`a 'b c' "d\"e" f\ g ''`)
	if want := []string{"a", "b c", `d"e`, "f g", ""}; err != nil || !slices.Equal(got, want) {
		t.Errorf("splitWords = %q, %v, want %q", got, err, want)
	}
	for _, command := range []string{"a > b", "a && b", "a 'b", "a $(b)"} {
		if got, err := splitWords(command); err == nil {
			t.Errorf("splitWords(%q) = %q, want an error", command, got)
		}
	}
}

func TestLower_ForcedInclude(t *testing.T) {
	opts := project(t, map[string]string{"main.c": "", "b/config.h": "#define X\n", "b/build.ninja": customRule})
	library := compiled("a", "shared library", opts)
	library.TargetSources[0].Parameters = []string{"-include", opts.BuildDir + "/config.h"}
	pkg, err := Lower(&Introspect{Targets: []Target{library}}, opts)
	if err != nil {
		t.Fatal(err)
	}
	a := rules(pkg)["a"]
	if !slices.Equal(a.Copts, []string{"-include", "config.h"}) || !slices.Equal(a.Includes, []string{"."}) || !slices.Equal(a.Hdrs, []string{"config.h"}) {
		t.Errorf("Copts = %v, Includes = %v, Hdrs = %v", a.Copts, a.Includes, a.Hdrs)
	}
}

func TestLower_GeneratedObject(t *testing.T) {
	opts := project(t, map[string]string{
		"main.c":         "",
		"fast.asm":       "%include \"common.asm\"\n%include \"config.asm\"\n",
		"inc/common.asm": "",
		"b/config.asm":   "",
		"b/build.ninja": customRule + "build liba.so.p/fast.obj: CUSTOM_COMMAND ../fast.asm\n" +
			" COMMAND = /usr/bin/nasm -f elf64 -I ../inc/ -I./ ../fast.asm -o liba.so.p/fast.obj\n\n" +
			"build liba.so: LINK liba.so.p/main.c.o liba.so.p/fast.obj\n",
	})
	pkg, err := Lower(&Introspect{Targets: []Target{compiled("a", "shared library", opts)}}, opts)
	if err != nil {
		t.Fatal(err)
	}
	if want, got := []string{"liba.so.p/fast.obj", "main.c"}, sorted(rules(pkg)["a"].Srcs); !slices.Equal(got, want) {
		t.Errorf("Srcs = %v, want %v", got, want)
	}
	if want, got := []string{":files_inc", "config.asm", "fast.asm", "inc/common.asm"}, sorted(rules(pkg)["generate_liba.so.p_fast.obj"].Srcs); !slices.Equal(got, want) {
		t.Errorf("Srcs of the generator = %v, want %v", got, want)
	}
}

func TestLower_CopyToSamePlace(t *testing.T) {
	opts := project(t, map[string]string{
		"gen/tool.py": "",
		"b/build.ninja": customRule + "build gen/tool.py: CUSTOM_COMMAND ../gen/tool.py\n" +
			" COMMAND = /usr/bin/meson --internal copy ../gen/tool.py gen/tool.py\n",
	})
	target := custom("tool.py", opts, []string{"meson", "--internal", "copy", "@INPUT@", "@OUTPUT@"}, "gen/tool.py")
	pkg, err := Lower(&Introspect{Targets: []Target{target}}, opts)
	if err != nil {
		t.Fatal(err)
	}
	if tool := rules(pkg)["tool.py"]; tool.Kind != ir.KindFilegroup || !slices.Equal(tool.Srcs, []string{"gen/tool.py"}) {
		t.Errorf("rule = %+v", tool)
	}
}

// TestLower_CommandUsesCopies has a command whose script finds a copied module
// next to itself, like gdbus-codegen of glib does.
func TestLower_CommandUsesCopies(t *testing.T) {
	opts := project(t, map[string]string{
		"gen/module.py": "",
		"b/gen/tool":    "",
		"b/build.ninja": customRule + "build gen/module.py: CUSTOM_COMMAND ../gen/module.py\n" +
			" COMMAND = /usr/bin/meson --internal copy ../gen/module.py gen/module.py\n\n" +
			"build out.c: CUSTOM_COMMAND | gen/tool gen/module.py\n" +
			" COMMAND = /usr/bin/python3 gen/tool --output out.c\n",
	})
	module := custom("module.py", opts, []string{"meson", "--internal", "copy", "@INPUT@", "@OUTPUT@"}, "gen/module.py")
	out := custom("out.c", opts, []string{opts.BuildDir + "/gen/tool", "--output", "@OUTPUT@"}, "out.c")
	pkg, err := Lower(&Introspect{Targets: []Target{module, out}}, opts)
	if err != nil {
		t.Fatal(err)
	}
	rule := rules(pkg)["generate_out.c"]
	if !slices.Contains(rule.Srcs, "gen/module.py") || !slices.Contains(rule.Srcs, "gen/tool") {
		t.Errorf("Srcs = %v", rule.Srcs)
	}
	if want := `cp "$$src/gen/module.py" "$$src/_build/gen/module.py"`; !strings.Contains(rule.GenruleCmd, want) {
		t.Errorf("GenruleCmd = %s, want it to contain %s", rule.GenruleCmd, want)
	}
}

// TestLower_SharedOfStatic has a shared library that consists of a static one with
// the same name, like in libsrtp2 and systemd.
func TestLower_SharedOfStatic(t *testing.T) {
	opts := project(t, map[string]string{"main.c": "", "b/build.ninja": customRule})
	static := compiled("a", "static library", opts)
	static.Filename = []string{opts.BuildDir + "/liba.a"}
	shared := compiled("a", "shared library", opts)
	shared.TargetSources = []TargetSource{{
		Linker:     []string{"cc"},
		Parameters: []string{"-shared", "-Wl,--whole-archive", "liba.a", "-Wl,--no-whole-archive"},
	}}
	pkg, err := Lower(&Introspect{Targets: []Target{static, shared}}, opts)
	if err != nil {
		t.Fatal(err)
	}
	if got := rules(pkg)["a"].Srcs; !slices.Equal(got, []string{"main.c"}) {
		t.Errorf("Srcs of the static library = %v", got)
	}
	if got := rules(pkg)["liba.so"].Deps; !slices.Equal(got, []string{":a"}) {
		t.Errorf("Deps of the shared library = %v", got)
	}
}
