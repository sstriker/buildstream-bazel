package main

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/manifest"
)

func ptr(s string) *string { return &s }

func lowered(t *testing.T, report *backendReport, sources []string, imports *manifest.Resolver) map[string]Target {
	t.Helper()
	targets, err := lowerReport(report, sources, imports, args{})
	if err != nil {
		t.Fatal(err)
	}
	result := map[string]Target{}
	for _, target := range targets {
		result[target.Name] = target
	}
	Emit(targets) // panics if it isn't valid
	return result
}

func TestLowerReport(t *testing.T) {
	report := &backendReport{
		Name:          "Sample.Project",
		Requires:      []string{"known>=1", "unknown", "for-tests; extra == 'test'"},
		PythonInclude: "/usr/include/python3.15",
		Files: []installedFile{
			{Path: "sample/__init__.py", Source: ptr("src/sample/__init__.py")},
			{Path: "sample/data.txt", Source: ptr("src/sample/data.txt")},
			{Path: "sample/_version.py", Text: "version = '1'\n"},
			{Path: "single.py", Source: ptr("src/single.py")},
			{Path: "sample/_fast.c", Text: "code"},
		},
		Extensions: []extension{{
			Name: "sample._fast", File: "_fast.so",
			Sources: []string{"src/sample/_fast.c"}, Headers: []string{"src/sample/fast.h"}, IncludedSources: []string{"src/sample/part.c"},
			IncludeDirs: []string{"/usr/include/python3.15"},
			Defines:     [][]any{{"NAME", `"a b"`}, {"EMPTY", nil}, {"N", 1}},
			Libraries:   []string{"m", "own"},
			CompileArgs: []string{"-O3", "-flto"},
		}},
		Libraries: []extension{{Name: "own", Sources: []string{"src/own.c"}, IncludedSources: []string{"src/part.c"}, CompileArgs: []string{"-std=c11"}}},
		Generated: []string{"src/sample/_fast.c"},
		Cython: []cythonModule{{
			Source: "src/sample/_fast.pyx", Output: "src/sample/_fast.c", LanguageLevel: "3str", Directives: map[string]any{"binding": true},
		}},
	}
	imports := &manifest.Imports{Version: 1, Elements: []*manifest.Element{{Name: "e", Exports: []*manifest.Export{
		{CMakeTarget: "known", BazelLabel: "@known//:python_known"},
	}}}}
	resolver, err := manifest.Index(imports)
	if err != nil {
		t.Fatal(err)
	}
	got := lowered(t, report, []string{
		"src/sample/__init__.py", "src/sample/_fast.pyx", "src/sample/_fast.pxd", "src/sample/data.txt", "src/sample/fast.h", "src/sample/part.c", "src/single.py",
	}, resolver)

	sample := got["sample"]
	for _, want := range []struct {
		name      string
		got, want []string
	}{
		{"srcs", sample.Srcs, []string{"src/sample/__init__.py", "src/sample/_version.py"}},
		{"data", sample.Data, []string{"src/sample/data.txt", "src/sample/_fast.c", "src/sample/_fast.so"}},
		{"rule for generated code", got["generate_src_sample__fast.c"].Outs, nil},
		{"imports", sample.Imports, []string{"src"}},
		{"deps", sample.Deps, []string{"@known//:python_known"}},
		{"srcs of a module", got["single"].Srcs, []string{"src/single.py"}},
		{"all", got["python_sample-project"].Deps, []string{":sample", ":single"}},
		{"unresolved", report.Unresolved, []string{"unknown"}},
		{"generated", got["generate_src_sample__version.py"].Outs, []string{"src/sample/_version.py"}},
		{"Cython", got["cython_src_sample__fast.c"].Srcs, []string{"src/sample/__init__.py", "src/sample/_fast.pxd", "src/sample/_fast.pyx"}},
		{"extension", got["src/sample/_fast.so"].Srcs, []string{"src/sample/_fast.c", "src/sample/fast.h"}},
		{"extension's deps", got["src/sample/_fast.so"].Deps, []string{":included_by_src_sample__fast.so", ":library_own", "@rules_python//python/cc:current_py_cc_headers"}},
		{"defines", got["src/sample/_fast.so"].Extension.LocalDefines, []string{`NAME=\"a\ b\"`, "EMPTY", "N=1"}},
		{"includes", got["src/sample/_fast.so"].Extension.Includes, []string{"src/sample"}},
		{"copts", got["src/sample/_fast.so"].Extension.Copts, []string{"-O3"}},
		{"library", got["library_own"].Srcs, []string{"src/own.c"}},
		{"library's deps", got["library_own"].Deps, []string{":included_by_library_own"}},
		{"library's copts", got["library_own"].Extension.Copts, []string{"-std=c11"}},
		{"linkopts", got["src/sample/_fast.so"].Extension.Linkopts, []string{"-lm"}},
	} {
		if !slices.Equal(want.got, want.want) {
			t.Errorf("%s = %q, want %q", want.name, want.got, want.want)
		}
	}
	if command := got["cython_src_sample__fast.c"].Text; !strings.HasPrefix(command, "cython -3 -X binding=True ") {
		t.Errorf("command = %q", command)
	}
}

func TestLowerReport_Refusals(t *testing.T) {
	for name, report := range map[string]*backendReport{
		"other compiler":    {Name: "a", Files: []installedFile{{Path: "a/b.so", Binary: true}}},
		"unknown generator": {Name: "a", Generated: []string{"a/lexer.c"}},
		"objects":           {Name: "a", Extensions: []extension{{Name: "a.b", File: "b.so", Objects: []string{"x.o"}}}},
	} {
		if _, err := lowerReport(report, nil, nil, args{}); err == nil {
			t.Errorf("%s: no failure", name)
		}
	}
}

func TestNewBundle(t *testing.T) {
	got := newBundle(&backendReport{Extensions: []extension{{Name: "a.b._fast", File: "_fast.so"}, {Name: "top", File: "top.so"}}})
	if want := map[string]string{"a/b/_fast.so": "library", "top.so": "library"}; !maps.Equal(got.Placeholders, want) {
		t.Errorf("got %v, want %v", got.Placeholders, want)
	}
}

const testBackend = `
import zipfile
def build_wheel(directory, settings=None, metadata=None):
    with zipfile.ZipFile(directory + "/sample-1-py3-none-any.whl", "w") as f:
        f.write("sample.py")
        f.writestr("sample-1.dist-info/METADATA", "Name: sample\nVersion: 1\n")
    return "sample-1-py3-none-any.whl"
`

func TestRunBackend_Wheel(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("there is no python3")
	}
	source, out := t.TempDir(), t.TempDir()
	for name, content := range map[string]string{
		"pyproject.toml": "[build-system]\nrequires = []\nbuild-backend = 'backend'\nbackend-path = ['.']\n",
		"backend.py":     testBackend,
		"sample.py":      "",
	} {
		if err := os.WriteFile(filepath.Join(source, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	a := args{
		python: python, sourceRoot: source, outBuild: filepath.Join(out, "BUILD.bazel"),
		outReport: filepath.Join(out, "report.json"), outWheelDir: filepath.Join(out, "wheel"),
	}
	if err := run(a); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(a.outWheelDir, "sample-1-py3-none-any.whl")); err != nil {
		t.Error(err)
	}
	content, err := os.ReadFile(a.outReport)
	if err != nil {
		t.Fatal(err)
	}
	report := map[string]map[string]map[string]string{}
	if err := json.Unmarshal(content, &report); err == nil && report["bundle"]["placeholders"] == nil {
		t.Errorf("no bundle in %s", content)
	}
}

func TestBesideGenerated(t *testing.T) {
	l := &wheelLayout{report: &backendReport{Generated: []string{"a/x.c", "top.c"}}}
	for _, test := range []struct {
		source        string
		headers, want []string
	}{
		{"a/x.c", []string{"a/x.h", "b/y.h", "a/c/z.h", "top.h"}, []string{"a", "b"}},
		{"top.c", []string{"top.h", "a/x.h"}, []string{"."}},
		{"a/y.c", []string{"a/x.h"}, nil},
	} {
		if got := l.besideGenerated(extension{Sources: []string{test.source}, Headers: test.headers}); !slices.Equal(got, test.want) {
			t.Errorf("%s: got %q, want %q", test.source, got, test.want)
		}
	}
}
