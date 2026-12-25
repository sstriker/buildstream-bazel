package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/ir"
	"github.com/sstriker/buildstream-bazel/internal/manifest"
)

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func expectList(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s = %q, want %q", what, got, want)
	}
}

// Modeled after FreeType: headers that are generated, chosen by macros and
// that include source files, and dependencies that other elements provide.
func TestLower_HeadersAndDependencies(t *testing.T) {
	src, build := t.TempDir(), t.TempDir()
	writeTree(t, src, map[string]string{
		"src/all.c":         "#include \"part.c\"\n#include <config.h>\n#  include FT_MODULES\n#include <stdio.h>\n",
		"src/part.c":        "#include <pub/api.h>\n",
		"include/pub/api.h": "#define EXTRA_H <pub/extra.h>\n",
		// Only a macro refers to this one.
		"include/pub/extra.h":  "",
		"include/pub/unused.h": "",
		"include/pub/other.h":  "",
		"gen.py":               "",
		"modules.cfg":          "",
	})
	writeTree(t, build, map[string]string{"config.h": "#define A 1\n"})
	yes, no := true, false
	intro := &Introspect{
		ProjectInfo: ProjectInfo{Name: "ft"},
		Targets: []Target{
			{
				Name: "modules.h", ID: "modules.h@cus", Type: "custom", BuildByDefault: &yes,
				Filename: []string{build + "/modules.h"},
				TargetSources: []TargetSource{{
					Language: "unknown",
					Compiler: []string{"/usr/bin/python3", src + "/gen.py", "@INPUT@", "--output=@OUTPUT@"},
					Sources:  []string{src + "/modules.cfg"},
				}},
			},
			{
				Name: "reference documentation", ID: "docs@cus", Type: "custom", BuildByDefault: &no,
				Filename:      []string{build + "/docs"},
				TargetSources: []TargetSource{{Language: "unknown", Compiler: []string{"docs", "@OUTDIR@"}}},
			},
			{
				Name: "ft", ID: "ft@sha", Type: "shared library",
				Filename:     []string{build + "/libft.so"},
				Depends:      []string{"modules.h@cus"},
				Dependencies: []string{"zlib", "bz2"},
				TargetSources: []TargetSource{
					{
						Language: "c", Machine: "host",
						Parameters: []string{"-I" + build, "-I" + src + "/include", "-I/prefix/include", "-flto=auto", "-DFT_MODULES=<modules.h>", "-DZ"},
						Sources:    []string{src + "/src/all.c"},
					},
					{
						Linker:     []string{"cc"},
						Parameters: []string{"-flto=auto", "-Wl,--start-group", "/prefix/lib/libz.so", "-lbz2", "-Wl,--end-group"},
					},
				},
			},
		},
		Dependencies: []Dependency{{
			Name:        "zlib",
			CompileArgs: []string{"-I/prefix/include", "-DZ"},
			LinkArgs:    []string{"/prefix/lib/libz.so"},
		}},
		InstallPlan: InstallPlan{Headers: map[string]InstallPlanEntry{src + "/include/pub/other.h": {}}},
	}
	export := func(name string) *manifest.Element {
		return &manifest.Element{Name: name, Exports: []*manifest.Export{{
			CMakeTarget: name + "::lib", BazelLabel: "//elements/" + name, LinkLibraries: []string{name},
		}}}
	}
	imports, err := manifest.Index(&manifest.Imports{
		Version:  1,
		Elements: []*manifest.Element{export("z"), export("bz2")},
	})
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := Lower(intro, LowerOptions{
		SourceRoot: src,
		BuildDir:   build,
		Imports:    imports,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(pkg.Targets) != 3 {
		t.Fatalf("got %d targets, want 3", len(pkg.Targets))
	}

	custom := pkg.Targets[0]
	if want := "generate_modules.h"; custom.Name != want {
		t.Errorf("name = %q, want %q", custom.Name, want)
	}
	if want := "python3 $(location gen.py) $(location modules.cfg) --output=$(location modules.h)"; custom.GenruleCmd != want {
		t.Errorf("cmd = %q, want %q", custom.GenruleCmd, want)
	}
	expectList(t, "srcs of the command", custom.Srcs, "modules.cfg", "gen.py")

	library := pkg.Targets[1]
	expectList(t, "srcs", library.Srcs, "src/all.c")
	expectList(t, "hdrs", library.Hdrs, "config.h", "include/pub/api.h", "include/pub/extra.h", "include/pub/other.h", "modules.h")
	expectList(t, "textual_hdrs", library.TextualHdrs, "src/part.c")
	expectList(t, "includes", library.Includes, "include", ".")
	expectList(t, "copts", library.Copts)
	expectList(t, "linkopts", library.LinkOpts)
	expectList(t, "local_defines", library.LocalDefines, "FT_MODULES=<modules.h>", "Z")
	expectList(t, "deps", library.Deps, "//elements/bz2", "//elements/z")

	configured := pkg.Targets[2]
	if configured.Kind != ir.KindWriteFile || configured.WriteFileOut != "config.h" {
		t.Errorf("got %v for %q, want a write_file for config.h", configured.Kind, configured.WriteFileOut)
	}
}

func TestMesonEnv_PassesLocationOfDependencies(t *testing.T) {
	t.Setenv("PKG_CONFIG_LIBDIR", "/prefix/lib/pkgconfig")
	t.Setenv("CFLAGS", "-O3")
	env := mesonEnv("/home")
	if !slices.Contains(env, "PKG_CONFIG_LIBDIR=/prefix/lib/pkgconfig") {
		t.Error("pkg-config doesn't find the dependencies")
	}
	if slices.Contains(env, "CFLAGS=-O3") {
		t.Error("the environment should not affect how projects get built")
	}
}
