package bazelidiom_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/bazelidiom"
)

// codes returns "target code" of all findings.
func codes(t *testing.T, body string) []string {
	t.Helper()
	findings, err := bazelidiom.Audit([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	var result []string
	for _, f := range findings {
		result = append(result, f.Target+" "+f.Code)
	}
	slices.Sort(result)
	return result
}

func TestAudit_Compiling(t *testing.T) {
	for name, test := range map[string]struct {
		body string
		want []string
	}{
		"sources in several targets": {`
cc_library(name = "a", srcs = ["x.c", "y.c", "h.h"], copts = ["-DX"])
cc_binary(name = "b", srcs = ["x.c", "y.c", "h.h", "b.c"], copts = ["-DX"])
cc_binary(name = "other_flags", srcs = ["x.c"], copts = ["-DY"])
cc_binary(name = "other_directory", srcs = ["x.c"], copts = ["-DX"], local_includes = ["."])
`, []string{"b duplicate-compile"}},
		"a program with several sets of flags": {`
cc_binary(name = "a", deps = [":a_objects_0", ":a_objects_1"])
cc_binary(name = "b", deps = [":a_objects_0"])
cc_binary(name = "c", deps = [":a_objects"])
`, []string{"c empty-srcs"}},
		"compilation mode": {`
cc_library(name = "a", srcs = ["a.c"], copts = ["-O2", "-Wall", "-g"])
cc_library(name = "b", srcs = ["b.c"], copts = ["-gdwarf-4", "-O2g"])
`, []string{"a raw-compilation-mode-flag"}},
		"repository in flags": {`
cc_library(name = "a", srcs = ["a.c"], copts = ["-Iexternal/x/include"])
cc_library(name = "b", srcs = ["b.c"], copts = ["-iquote", "$(BINDIR)/external/x"])
cc_library(name = "c", srcs = ["c.c"], copts = ["-Iinclude", "-DX=external/x"], local_includes = ["."])
`, []string{"a repository-path-in-copts", "b repository-path-in-copts"}},
		"other languages": {`
rust_library(name = "a")
py_binary(name = "b", srcs = ["b.py"])
py_library(name = "namespace")
`, []string{"a empty-srcs"}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := codes(t, test.body); !slices.Equal(got, test.want) {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}
}

func TestReport(t *testing.T) {
	name := filepath.Join(t.TempDir(), "a", "idiom.json")
	var output strings.Builder
	if err := bazelidiom.Report([][]byte{[]byte(`cc_library(name = "ok", srcs = ["a.c"])`)}, &output, name); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(name); err != nil || string(body) != "[]" || output.Len() != 0 {
		t.Errorf("got %q, %q, %v", body, output.String(), err)
	}
	if err := bazelidiom.Report([][]byte{[]byte(`cc_library(name = "a")`), []byte(`cc_import(name = "b")`)}, &output, name); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	var findings []bazelidiom.Finding
	if err := json.Unmarshal(body, &findings); err != nil || len(findings) != 2 || findings[1].Target != "b" {
		t.Errorf("got %v, %v", findings, err)
	}
	if !strings.Contains(output.String(), "cc_library(a): empty-cc-library: ") {
		t.Errorf("printed %q", output.String())
	}
}
