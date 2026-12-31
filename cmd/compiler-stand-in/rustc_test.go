package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseCrate(t *testing.T) {
	c := parseCrate(strings.Fields("--crate-name x --edition=2021 src/lib.rs --error-format=json --json=diagnostic-rendered-ansi,artifacts --crate-type rlib,cdylib " +
		"--emit=dep-info,metadata,link -C opt-level=3 -C metadata=12 -C extra-filename=-34 --out-dir deps -L dependency=deps -Lnative=build/out " +
		"--extern y=deps/liby-5.rmeta --extern proc_macro -l static=z -Clink-arg=-Wl,-soname,libx.so.1 -Cdebuginfo=1"))
	if c.name != "x" || c.source != "src/lib.rs" || c.args[c.output] != "deps" || !c.notifies || c.prints || c.isScript() || !c.isReplaceable() {
		t.Errorf("unexpected crate: %+v", c)
	}
	expectList(t, "native directories", c.native, "build/out")
	expectList(t, "libraries", c.libraries, "static=z")
	expectList(t, "arguments of the linker", c.linkerArgs, "-Wl,-soname,libx.so.1")
	if len(c.externs) != 1 || len(c.dependencies) != 1 || c.args[c.dependencies[0]] != "dependency=deps" {
		t.Errorf("externs = %v, dependencies = %v", c.externs, c.dependencies)
	}
	outputs := c.outputs()
	if len(outputs) != 3 || outputs["libx-34.rlib"] != "lib" || outputs["libx-34.rmeta"] != "lib" || outputs["libx-34.so"] != "cdylib" {
		t.Errorf("outputs = %v", outputs)
	}
	for _, other := range []string{"-vV", "--crate-name ___ --print=file-names --crate-type bin -", "--crate-name probe --crate-type=lib --emit=metadata --out-dir . -"} {
		if parseCrate(strings.Fields(other)).isReplaceable() {
			t.Errorf("%s doesn't compile a crate of the build", other)
		}
	}
}

// TestCargo has a crate that can't be compiled use another one, of which a build script runs.
func TestCargo(t *testing.T) {
	if _, err := exec.LookPath("cargo"); err != nil {
		t.Skip(err)
	}
	p := newProject(t, map[string]string{
		"Cargo.toml":       "[package]\nname = \"app\"\nversion = \"1.0.0\"\nedition = \"2021\"\n[dependencies]\nused = { path = \"used\" }\n[build-dependencies]\nused = { path = \"used\" }\n",
		"build.rs":         "fn main() { std::fs::write(std::env::var(\"OUT_DIR\").unwrap() + \"/out.rs\", used::text()).unwrap(); }\n",
		"src/main.rs":      "This is not Rust.\n",
		"used/Cargo.toml":  "[package]\nname = \"used\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"used/src/lib.rs":  "pub mod sub; pub fn text() -> &'static str { include_str!(\"../../text\") }\n",
		"used/src/sub.rs":  "",
		"used/tests/it.rs": "",
		"text":             "written",
	})
	wrapper := filepath.Join(p.directory, "bin", rustcWrapper)
	if err := os.Symlink("../stand-in", wrapper); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RUSTC_WRAPPER", wrapper)
	t.Setenv("CARGO_TARGET_DIR", filepath.Join(p.root, "target"))
	if output, err := p.run("cargo", "build", "--offline", "--release"); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	if !p.isPlaceholder("target/release/app") {
		t.Error("the program isn't a placeholder")
	}
	written, _ := filepath.Glob(p.root + "/target/release/build/app-*/out/out.rs")
	if len(written) != 1 {
		t.Fatalf("the build script wrote %q", written)
	}
	if data, err := os.ReadFile(written[0]); err != nil || string(data) != "written" {
		t.Errorf("the build script wrote %s, %v", data, err)
	}
	lists, _ := filepath.Glob(p.directory + "/state/headers/*")
	if !slices.ContainsFunc(lists, func(name string) bool {
		data, _ := os.ReadFile(name)
		list := strings.Split(string(data), "\n")
		return slices.Contains(list, p.root+"/used/src/sub.rs") && slices.Contains(list, p.root+"/text") && !slices.Contains(list, p.root+"/used/tests/it.rs")
	}) {
		t.Error("no crate has the files of its package")
	}
}
