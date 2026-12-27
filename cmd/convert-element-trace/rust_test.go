package main

import (
	"strings"
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/ir"
	"github.com/sstriker/buildstream-bazel/internal/manifest"
)

// rustc records a command like that of Cargo, together with the dependency
// file that it creates.
func (f *builtTreeFixture) rustc(output, arguments string, dependencies ...string) {
	f.run("", "rustc "+arguments)
	f.write(f.root+"/"+output, "")
	extension := strings.LastIndexByte(output, '.')
	if extension < 0 {
		extension = len(output)
	}
	depInfo := output[:extension] + ".d"
	depInfo = strings.Replace(depInfo, "/lib", "/", 1)
	f.write(f.root+"/"+depInfo, strings.ReplaceAll(strings.Join(dependencies, "\n"), "ROOT", f.root))
}

func attribute(t *testing.T, target ir.Target, name string) ir.NativeAttr {
	t.Helper()
	if target.NativeRule == nil {
		t.Fatalf("%s is not a rule for Rust", target.Name)
	}
	for _, attr := range target.NativeRule.Attrs {
		if attr.Name == name {
			return attr
		}
	}
	return ir.NativeAttr{}
}

func TestBuiltTree_Cargo(t *testing.T) {
	f := newBuiltTreeFixture(t, "build.rs", "src/main.rs", "src/a.rs", "src/help.txt", "Cargo.toml",
		"vendor/dep/lib.rs", "vendor/old/lib.rs", "vendor/macros/lib.rs", "vendor/cc/lib.rs", "target/build/out/gen.rs")
	f.write(f.root+"/Cargo.toml", "[package]\nname = \"some-tool\"\n[dependencies]\nname = \"x\"\n")
	f.run("", "rustc - --crate-name ___ --print=file-names")
	f.rustc("target/libcc-1.rlib", "--crate-name cc vendor/cc/lib.rs --crate-type lib --emit=dep-info,metadata,link --out-dir target -C extra-filename=-1",
		"x: vendor/cc/lib.rs")
	f.rustc("target/build_script_build-2", "--crate-name build_script_build build.rs --crate-type bin --emit=dep-info,link --out-dir target -C extra-filename=-2 --extern cc=target/libcc-1.rlib",
		"x: build.rs")
	f.rustc("target/libdep-3.rlib", "--crate-name dep --edition=2018 vendor/dep/lib.rs --crate-type lib --emit=dep-info,metadata,link --out-dir target -C extra-filename=-3 --cap-lints allow -l z",
		"x: vendor/dep/lib.rs")
	f.rustc("target/libdep-4.rlib", "--crate-name dep vendor/old/lib.rs --crate-type lib --emit=dep-info,metadata,link --out-dir target -C extra-filename=-4",
		"x: vendor/old/lib.rs")
	f.rustc("target/libmacros-5.so", "--crate-name macros vendor/macros/lib.rs --crate-type proc-macro --emit=dep-info,link --out-dir target -C prefer-dynamic -C extra-filename=-5 --extern proc_macro",
		"x: vendor/macros/lib.rs")
	f.rustc("target/some_tool-6", `--crate-name some_tool --edition=2021 src/main.rs --crate-type bin --emit=dep-info,link --out-dir target -C opt-level=3 `+
		`--cfg feature="b" --cfg feature="a" --cfg unix_like --check-cfg cfg(docsrs) -C metadata=1 -C extra-filename=-6 -L dependency=target `+
		`--extern dep=target/libdep-3.rmeta --extern old_dep=target/libdep-4.rlib --extern macros=target/libmacros-5.so`,
		"ROOT/target/some_tool-6: src/main.rs src/a.rs src/help.txt ROOT/target/build/out/gen.rs", "",
		"src/a.rs:", "", "# env-dep:OUT_DIR=ROOT/target/build/out", "# env-dep:CARGO_PKG_VERSION=1.2", "# env-dep:UNSET")

	tree := f.tree()
	var err error
	tree.imports, err = manifest.Index(&manifest.Imports{Version: 1, Elements: []*manifest.Element{{
		Name: "zlib", Exports: []*manifest.Export{{CMakeTarget: "zlib::z", BazelLabel: "//elements/zlib:z", LinkLibraries: []string{"z"}}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	targets := f.convert(tree)
	if len(tree.refused) != 0 {
		t.Fatalf("unexpected refusals: %v", tree.refused)
	}
	if len(targets) != 4 {
		t.Errorf("got targets %q", sortedNames(targets))
	}
	program := targets["some_tool"]
	if program.NativeRule.Kind != "rust_binary" {
		t.Errorf("some_tool is a %s", program.NativeRule.Kind)
	}
	expectList(t, "srcs", attribute(t, program, "srcs").List, "src/a.rs", "src/main.rs", "target/build/out/gen.rs")
	expectList(t, "compile_data", attribute(t, program, "compile_data").List, "Cargo.toml", "src/help.txt")
	expectList(t, "crate_features", attribute(t, program, "crate_features").List, "a", "b")
	expectList(t, "rustc_flags", attribute(t, program, "rustc_flags").List, "-Copt-level=3", "--cfg=unix_like")
	expectList(t, "deps", attribute(t, program, "deps").List, ":dep-3", ":dep-4")
	expectList(t, "proc_macro_deps", attribute(t, program, "proc_macro_deps").List, ":macros")
	if aliases := attribute(t, program, "aliases").Dict; len(aliases) != 1 || aliases[":dep-4"] != "old_dep" {
		t.Errorf("got aliases %v", aliases)
	}
	environment := attribute(t, program, "rustc_env").Dict
	for name, want := range map[string]string{
		"CARGO_MANIFEST_DIR": "$${pwd}/elements/x",
		"CARGO_PKG_NAME":     "some-tool",
		"CARGO_PKG_VERSION":  "1.2",
		"OUT_DIR":            "$${pwd}/elements/x/target/build/out",
	} {
		if environment[name] != want {
			t.Errorf("%s = %q, want %q", name, environment[name], want)
		}
	}
	if _, ok := environment["UNSET"]; ok {
		t.Error("a variable that was not set got a value")
	}
	dep := targets["dep-3"]
	expectList(t, "deps of dep", attribute(t, dep, "deps").List, "//elements/zlib:z")
	expectList(t, "visibility of dep", attribute(t, dep, "visibility").List, "//visibility:private")
	if name := attribute(t, dep, "crate_name").Str; name != "dep" {
		t.Errorf("got crate_name %q", name)
	}
}
