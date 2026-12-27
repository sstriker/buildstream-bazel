package main

import (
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
		},
		Extensions: []extension{{
			Name: "sample._fast", File: "_fast.so",
			Sources: []string{"src/sample/_fast.c"}, Headers: []string{"src/sample/fast.h"}, IncludedSources: []string{"src/sample/part.c"},
			IncludeDirs: []string{"/usr/include/python3.15"},
			Defines:     [][]any{{"NAME", `"a b"`}, {"EMPTY", nil}, {"N", 1}},
			Libraries:   []string{"m"},
			CompileArgs: []string{"-O3", "-flto"},
		}},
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
		{"data", sample.Data, []string{"src/sample/data.txt", "src/sample/_fast.so"}},
		{"imports", sample.Imports, []string{"src"}},
		{"deps", sample.Deps, []string{"@known//:python_known"}},
		{"srcs of a module", got["single"].Srcs, []string{"src/single.py"}},
		{"all", got["python_sample-project"].Deps, []string{":sample", ":single"}},
		{"unresolved", report.Unresolved, []string{"unknown"}},
		{"generated", got["generate_src_sample__version.py"].Outs, []string{"src/sample/_version.py"}},
		{"Cython", got["cython_src_sample__fast.c"].Srcs, []string{"src/sample/__init__.py", "src/sample/_fast.pxd", "src/sample/_fast.pyx"}},
		{"extension", got["src/sample/_fast.so"].Srcs, []string{"src/sample/_fast.c", "src/sample/fast.h"}},
		{"extension's deps", got["src/sample/_fast.so"].Deps, []string{":included_by_sample._fast", "@rules_python//python/cc:current_py_cc_headers"}},
		{"defines", got["src/sample/_fast.so"].Extension.LocalDefines, []string{`NAME=\"a\ b\"`, "EMPTY", "N=1"}},
		{"includes", got["src/sample/_fast.so"].Extension.Includes, []string{"src/sample"}},
		{"copts", got["src/sample/_fast.so"].Extension.Copts, []string{"-O3"}},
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
