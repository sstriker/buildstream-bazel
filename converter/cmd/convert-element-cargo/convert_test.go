package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// project has a program with a build script, a macro, a library that is used
// both by the program and its build script, and a dependency that has another
// name than its package.
var project = map[string]string{
	"Cargo.toml": `[package]
name = "hello"
version = "1.2.3"
edition = "2021"
authors = ["Somebody"]
[dependencies]
shared = { path = "vendor/shared" }
renamed = { path = "vendor/real-name", package = "real-name" }
derive = { path = "vendor/derive" }
unused = { path = "vendor/unused", optional = true }
[build-dependencies]
shared = { path = "vendor/shared", features = ["tool"] }
[dev-dependencies]
checks = { path = "vendor/checks" }
[[test]]
name = "plain"
harness = false
[profile.release]
panic = "abort"
[workspace]
members = ["cli"]
default-members = [".", "cli"]
resolver = "2"
`,
	"build.rs":                         "fn main() {}",
	"src/main.rs":                      `fn main() {}`,
	"tests/runs.rs":                    `#[test] fn runs() { env!("CARGO_BIN_EXE_hello"); }`,
	"tests/plain.rs":                   `fn main() {}`,
	"examples/unused.rs":               `fn main() {}`,
	"vendor/checks/Cargo.toml":         "[package]\nname = \"checks\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
	"vendor/checks/src/lib.rs":         "",
	"vendor/shared/Cargo.toml":         "[package]\nname = \"shared\"\nversion = \"0.1.0\"\nedition = \"2018\"\nlinks = \"shared\"\n[features]\ntool = []\n",
	"vendor/shared/build.rs":           "fn main() {}",
	"vendor/shared/src/lib.rs":         `const _: &str = env!("CARGO_PKG_RUST_VERSION");`,
	"vendor/shared/examples/a/main.rs": "fn main() {}",
	"vendor/real-name/Cargo.toml":      "[package]\nname = \"real-name\"\nversion = \"0.2.0\"\nedition = \"2021\"\n",
	"vendor/real-name/src/lib.rs":      "",
	"vendor/derive/Cargo.toml":         "[package]\nname = \"derive\"\nversion = \"0.3.0\"\nedition = \"2021\"\n[lib]\nproc-macro = true\n",
	"vendor/derive/src/lib.rs":         "",
	"vendor/unused/Cargo.toml":         "[package]\nname = \"unused\"\nversion = \"0.4.0\"\nedition = \"2021\"\n",
	"vendor/unused/src/lib.rs":         "",
	"cli/Cargo.toml":                   "[package]\nname = \"cli\"\nversion = \"0.5.0\"\nedition = \"2021\"\n",
	"cli/build.rs":                     "fn main() { std::fs::read(\"../data/list\").unwrap(); }",
	"cli/src/main.rs":                  "const TEXT: &str = include_str!(\"../../README.md\"); fn main() { println!(\"{TEXT}\") }",
	"README.md":                        "",
	"data/list":                        "",
}

func writeFiles(t *testing.T, root string, files map[string]string) {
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

// convert returns the BUILD files of a project. Unless live is set, it uses
// what cargo printed for it before.
func convert(t *testing.T, live bool, command ...string) (map[string]string, string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, root, project)
	a := args{sourceRoot: root, cargo: "cargo", command: command, outReport: filepath.Join(t.TempDir(), "report.json")}
	if !live {
		recorded := t.TempDir()
		for _, name := range []string{"unit-graph.json", "test-unit-graph.json", "metadata.json"} {
			body, err := os.ReadFile("testdata/" + name)
			if err != nil {
				t.Fatal(err)
			}
			writeFiles(t, recorded, map[string]string{name: strings.ReplaceAll(string(body), "@ROOT@", root)})
		}
		a.unitGraph, a.metadata = recorded+"/unit-graph.json", recorded+"/metadata.json"
		a.testUnitGraph = recorded + "/test-unit-graph.json"
	}
	if err := run(a); err != nil {
		t.Fatal(err)
	}
	result := map[string]string{}
	_ = filepath.WalkDir(root, func(path string, _ os.DirEntry, _ error) error {
		if filepath.Base(path) == "BUILD.bazel" {
			body, _ := os.ReadFile(path)
			rel, _ := filepath.Rel(root, filepath.Dir(path))
			result[rel] = string(body)
		}
		return nil
	})
	body, err := os.ReadFile(a.outReport)
	if err != nil {
		t.Fatal(err)
	}
	return result, string(body)
}

// checkProject checks the parts that matter, and does not depend on the version
// of Cargo.
func checkProject(t *testing.T, files map[string]string, report string) {
	t.Helper()
	for dir, wants := range map[string][]string{
		".": {
			"cargo_build_script(\n    name = \"hello_build_script\"",
			"rust_binary(\n    name = \"hello\"",
			"aliases = {\"//vendor/real-name:real-name\": \"renamed\"}",
			"proc_macro_deps = [\"//vendor/derive:derive\"]",
			"deps = [\"//vendor/shared:shared_lib\"]",
			"rustc_flags = [\"-Cpanic=abort\"]",
			"\"CARGO_BIN_NAME\": \"hello\"",
			"filegroup(\n    name = \"data_list_files\"",
			"\"CARGO_PKG_AUTHORS\": \"Somebody\"",
			"\"vendor/**\"",
			"rust_test(\n    name = \"hello_test\",\n    crate = \":hello\"",
			"rust_test(\n    name = \"runs\"",
			"\"CARGO_BIN_EXE_hello\": \"$(rootpath :hello)\"",
			"use_libtest_harness = False",
		},
		"cli": {
			"+ [\"//:data_list_files\"]",
			"+ [\"//:README.md_files\"]",
		},
		"vendor/derive":    {"rust_proc_macro(\n    name = \"derive\""},
		"vendor/real-name": {"rust_library(\n    name = \"real-name\""},
		"vendor/shared": {
			"links = \"shared\"",
			"rust_library(\n    name = \"shared\"",
			"rust_library(\n    name = \"shared_lib\"",
			"crate_features = [\"tool\"]",
		},
	} {
		for _, want := range wants {
			if !strings.Contains(files[dir], want) {
				t.Errorf("%s lacks %s:\n%s", dir, want, files[dir])
			}
		}
	}
	if files["vendor/unused"] != "" {
		t.Errorf("a crate that is not used got converted")
	}
	if strings.Contains(files["."], "unused") {
		t.Errorf("an example got converted")
	}
	if !strings.Contains(report, `"//:hello"`) || strings.Contains(report, "vendor") {
		t.Errorf("unexpected report: %s", report)
	}
}

func TestConvert(t *testing.T) {
	files, report := convert(t, false)
	checkProject(t, files, report)
}

// TestConvert_Cargo notices if newer versions of Cargo behave differently.
func TestConvert_Cargo(t *testing.T) {
	if _, err := exec.LookPath("cargo"); err != nil {
		t.Skip("cargo is not available")
	}
	files, report := convert(t, true, "build", "--release", "--jobs", "4")
	checkProject(t, files, report)
}

func TestTestArguments(t *testing.T) {
	got := strings.Join(testArguments(strings.Fields("--release --bins --bin a -p b --lib --features x")), " ")
	if want := "--release -p b --features x"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestBuildArguments(t *testing.T) {
	for command, want := range map[string]string{
		"build --release --frozen":                                  "--release --frozen | --frozen",
		"+nightly --offline build -j4 --bin a --target-dir=/x -v":   "--offline --bin a | --offline",
		"install --jobs 4 --frozen --path cli --root /usr --locked": "--frozen --manifest-path cli/Cargo.toml --locked --bins --release | --frozen --manifest-path cli/Cargo.toml --locked",
		"install --debug --bin a --features x,y":                    "--bin a --features x,y | ",
	} {
		build, metadata, err := buildArguments(strings.Fields(command))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(build, " ") + " | " + strings.Join(metadata, " "); got != want {
			t.Errorf("%s: got %s, want %s", command, got, want)
		}
	}
	for _, command := range [][]string{{"test"}, {"build", "--bin"}, nil} {
		if build, _, err := buildArguments(slices.Clone(command)); err == nil {
			t.Errorf("%v: got %v, want an error", command, build)
		}
	}
}
