package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/emit/bazel"
)

func testIntrospect() *Introspect {
	program := func(name string, installed bool) Target {
		return Target{
			Name: name, ID: name + "@exe", Type: "executable", DefinedIn: "/src/meson.build",
			Filename: []string{"/build/" + name}, Installed: installed,
			TargetSources: []TargetSource{{Language: "c", Compiler: []string{"cc"}, Sources: []string{"/src/" + name + ".c"}}},
		}
	}
	return &Introspect{
		ProjectInfo: ProjectInfo{Name: "p"},
		Targets:     []Target{program("tool", true), program("check", false), program("bench", false)},
		Tests: []Test{
			{Name: "check", Cmd: []string{"/build/check", "-v"}, Timeout: 120, Suite: []string{"p", "p:quick", "p:manual"}, Parallel: true, Depends: []string{"check@exe", "tool@exe"}},
			{Name: "tool version", Cmd: []string{"/build/tool", "--version"}, Timeout: 30},
			{Name: "script", Cmd: []string{"/src/x.sh"}, Timeout: 30, Parallel: true},
			{Name: "elsewhere", Cmd: []string{"/build/check"}, Workdir: "/src/t", Timeout: 30},
			{Name: "fails", Cmd: []string{"/build/check"}, Timeout: 30, shouldFail: true},
		},
	}
}

func TestLower_Tests(t *testing.T) {
	pkg, report, err := LowerWithReport(testIntrospect(), LowerOptions{SourceRoot: "/src", BuildDir: "/build"})
	if err != nil {
		t.Fatal(err)
	}
	body, err := bazel.Emit(pkg)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"cc_test(\n    name = \"check_test\",\n    timeout = \"moderate\"",
		"args = [\"-v\"]", "tags = [\"quick\"]", "data = [\":tool\"]",
		"cc_library(\n    name = \"tool_code\"",
		"cc_binary(\n    name = \"tool\"",
		"cc_test(\n    name = \"tool_version\"", "tags = [\"exclusive\"]",
		"cc_binary(\n    name = \"bench\"",
		"cc_binary(\n    name = \"check\"", "cc_test(\n    name = \"check_test\"",
		"name = \"script\",\n    command = \"@TREE@/x.sh\",\n    directory = \"build\"",
		"name = \"elsewhere\",\n    command = \"@TREE@/build/check\",\n    directory = \"t\",\n    programs = {\":check\": \"build/check\"}",
		"name = \"fails\",\n    command = \"@TREE@/build/check\",\n    directory = \"build\",\n    must_fail = True",
	} {
		if !strings.Contains(string(body), want) {
			t.Errorf("the output lacks %s:\n%s", want, body)
		}
	}
	if len(report.Tests) != 0 {
		t.Errorf("got %v", report.Tests)
	}
	if got := strings.Join(report.NotInstalled, " "); got != "check bench" {
		t.Errorf("not installed: got %s", got)
	}
}

// TestConvert_Tests notices if other versions of Meson write something else.
func TestConvert_Tests(t *testing.T) {
	if _, err := exec.LookPath("meson"); err != nil {
		t.Skip("meson is not available")
	}
	root := t.TempDir()
	for name, body := range map[string]string{
		"meson.build": `project('p', 'c')
t = executable('t', 't.c')
test('passes', t, args: files('in.txt'), env: ['DIR=' + meson.current_source_dir()])
test('fails', t, should_fail: true)
`,
		"t.c": "int main(void) { return 0; }\n", "in.txt": "",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out := t.TempDir()
	if err := run(args{sourceRoot: root, outBuild: out + "/BUILD.bazel", outReport: out + "/report.json"}); err != nil {
		t.Fatal(err)
	}
	body, _ := os.ReadFile(out + "/BUILD.bazel")
	if !strings.Contains(string(body), `args = ["$(rootpath in.txt)"]`) || !strings.Contains(string(body), `"DIR": TEST_DIRECTORY`) {
		t.Errorf("unexpected output:\n%s", body)
	}
	if !strings.Contains(string(body), "must_fail = True") {
		t.Errorf("the test that needs to fail is another one:\n%s", body)
	}
}
