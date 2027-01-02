package steps

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

func describe(f *fixture) *DescriptionInputs {
	f.write("compiler/files/compiler.json", "{}")
	f.write("narrowed/digest", "abc")
	f.write("attempt/final", "")
	f.write("units/complete", "")
	f.write("units/units", "")
	return &DescriptionInputs{
		Attempts: []string{"attempt"}, Compiler: "compiler", Element: map[string]any{"kind": "make"},
		Narrowed: "narrowed", Interface: "units", InterfaceOutput: "interface_output",
	}
}

func checkExists(t *testing.T, expected map[string]bool) {
	t.Helper()
	for name, exists := range expected {
		if artifact.Exists(name) != exists {
			t.Errorf("%s exists: %t", name, !exists)
		}
	}
}

func TestDescribe(t *testing.T) {
	f := newFixture(t, "")
	in := describe(f)
	f.write("attempt/result/build_files.json", "{}")
	f.write("attempt/result/used_sources.json", "{}")
	f.write("attempt/result/changed/src/config.h", "")
	f.write("attempt/result/interface/complete", "")
	if err := Describe(in, "output"); err != nil {
		t.Fatal(err)
	}
	checkExists(t, map[string]bool{
		"interface_output/complete":                   true,
		"output/compiler.json":                        true,
		"output/introspection/build_files.json":       true,
		"output/introspection/changed/src/config.h":   true,
		"output/introspection/interface/complete":     true,
		"output/introspection/interface/units":        false,
		"output/introspection/used_sources.json":      false,
		"output/introspection/needed_sources.json":    false,
		"output/introspection/changed/src/other.h":    false,
		"output/introspection/interface/targets.json": false,
	})
	var made map[string]any
	if err := pyjson.ReadFile("output/made_from.json", &made); err != nil {
		t.Fatal(err)
	}
	expected := map[string]any{"element": map[string]any{"kind": "make"}, "sources": "abc"}
	if !reflect.DeepEqual(made, expected) {
		t.Errorf("made from %v", made)
	}
}

func TestDescribeRefused(t *testing.T) {
	f := newFixture(t, "")
	in := describe(f)
	f.write("attempt/result/failure.json", `{"code": "compiled-code-used", "message": "", "tier": 1}`)
	if err := Describe(in, "output"); err != nil {
		t.Fatal(err)
	}
	checkExists(t, map[string]bool{
		"interface_output/units":               true,
		"output/introspection/failure.json":    true,
		"output/introspection/interface/units": true,
	})
}

func TestDescribeFallback(t *testing.T) {
	for name, isComplete := range map[string]bool{"described": true, "incomplete": false} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, "")
			in := describe(f)
			in.Interface, in.Fallback = "", []string{"fallback"}
			f.write("attempt/result/build_files.json", "{}")
			f.write("attempt/result/interface/own", "")
			if isComplete {
				f.write("attempt/result/interface/complete", "")
			}
			if isDescribed(in.Attempts) != isComplete {
				t.Errorf("described: %t", !isComplete)
			}
			f.write("fallback/skipped", "")
			if err := Describe(in, "output"); (err == nil) != isComplete {
				t.Fatalf("without a fallback: %v", err)
			}
			if !isComplete {
				f.write("fallback/final", "")
				f.write("fallback/result/interface/units", "")
				if err := Describe(in, "output"); err != nil {
					t.Fatal(err)
				}
			}
			checkExists(t, map[string]bool{
				"interface_output/own":                  isComplete,
				"interface_output/units":                !isComplete,
				"output/introspection/build_files.json": true,
			})
		})
	}
}

func TestUnless(t *testing.T) {
	f := newFixture(t, "")
	f.write("other/final", "")
	f.write("other/result/interface/complete", "")
	if err := Attempt(&AttemptInputs{Unless: []string{"other"}}, "attempt", os.Stderr); err != nil {
		t.Fatal(err)
	}
	if err := Provide(&ProvideInputs{Unless: []string{"other"}}, "given"); err != nil {
		t.Fatal(err)
	}
	checkExists(t, map[string]bool{"attempt/skipped": true, "given/skipped": true})
}

func TestCompare(t *testing.T) {
	f := newFixture(t, "")
	f.write("description/compiler.json", "{}")
	f.write("description/introspection/a", "a")
	f.write("description/made_from.json", "{}")
	f.write("stored/compiler.json", "{}")
	f.write("stored/introspection/a", "a")
	stored := []string{"stored/introspection", "stored/compiler.json"}
	if err := Compare("description", stored); err != nil {
		t.Error(err)
	}
	f.write("stored/introspection/b", "b")
	f.write("stored/compiler.json", "{ }")
	err := Compare("description", stored)
	if err == nil || !strings.HasSuffix(err.Error(), ": introspection/b, compiler.json") {
		t.Errorf("got %v", err)
	}
}

func TestUseCompiler(t *testing.T) {
	f := newFixture(t, "")
	f.write("compiler/files/compiler.json", `{"others": ["other.bst", "binutils.bst"], "toolchain": {
		"links": [], "driver_providers": ["gcc.bst"], "implicit_providers": ["glibc.bst"],
		"program_providers": ["binutils.bst", "gcc.bst"]}}`)
	repositories := map[string]any{}
	for _, name := range []string{"other", "binutils", "gcc", "glibc", "libpng"} {
		repositories[name+".bst"] = "bst_" + name
	}
	a := &attempt{AttemptInputs: &AttemptInputs{Compiler: "compiler", Options: map[string]any{"repositories": repositories}}}
	if err := a.useCompiler(); err != nil {
		t.Fatal(err)
	}
	expected := map[string]any{
		"repositories": map[string]any{"binutils.bst": "bst_binutils", "libpng.bst": "bst_libpng"},
		"without_libc": true,
	}
	if !reflect.DeepEqual(a.Options, expected) {
		t.Errorf("got %v", a.Options)
	}
	if err := os.WriteFile("compiler/needed.json", []byte(`["a.bst"]`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.useCompiler(); err == nil || !strings.Contains(err.Error(), "a.bst") {
		t.Errorf("got %v", err)
	}
}
