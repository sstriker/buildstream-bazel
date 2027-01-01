package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/buildfile"
	"github.com/sstriker/buildstream-bazel/internal/testtree"
)

func newConversion() *conversion {
	return &conversion{project: "elements/p", options: options{ExternalRoot: "external/x+p/"}}
}

func TestUseExternalRoot(t *testing.T) {
	c := newConversion()
	for line, expected := range map[string]string{
		"cat elements/p/a":              "cat external/x+p/elements/p/a",
		"elements/p":                    "external/x+p/elements/p",
		"-Ielements/p/include":          "-Iexternal/x+p/elements/p/include",
		"$$root/elements/p/a":           "$$root/external/x+p/elements/p/a",
		`\"elements/p\"`:                `\"external/x+p/elements/p\"`,
		"-I=elements/p elements/p/b":    "-I=external/x+p/elements/p external/x+p/elements/p/b",
		"elements/project":              "elements/project",
		"//elements/p:a @a//elements/p": "//elements/p:a @a//elements/p",
		"external/x+p/elements/p":       "external/x+p/elements/p",
		"a.elements/p a-elements/p":     "a.elements/p a-elements/p",
	} {
		if result := c.useExternalRoot(line); result != expected {
			t.Errorf("%s became %s instead of %s", line, result, expected)
		}
	}
}

// fakeCMake puts a program in PATH that can only be found.
func fakeCMake(t *testing.T) {
	t.Helper()
	programs := testtree.Write(t, t.TempDir(), map[string]string{"cmake": ""})
	if err := os.Chmod(programs+"/cmake", 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", programs)
}

func adjusted(t *testing.T, c *conversion, text string) string {
	t.Helper()
	fakeCMake(t)
	result, err := c.adjust(strings.SplitAfter(text, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(result, "")
}

func TestReplaceLabels(t *testing.T) {
	c := newConversion()
	c.ReplaceLabels = map[string]string{"@a//:b": "@new//:$1", "//old:": "//other:"}
	const text = `    deps = ["@a//:b", "@a//:b.c", "//old:x"],`
	if result := adjusted(t, c, text); result != `    deps = ["@new//:$1", "@a//:b.c", "//other:x"],` {
		t.Error(result)
	}
}

func TestResponseFiles(t *testing.T) {
	const rule = "write_file(\n    name = \"a\",\n    out = \"OUT\",\n    content = [\n        \"-Ielements/p/a\",\n    ],\n)\n"
	for out, expected := range map[string]bool{"a.args": true, "a.data": true, "a.h": false} {
		result := adjusted(t, newConversion(), strings.ReplaceAll(rule, "OUT", out))
		if strings.Contains(result, "-Iexternal/x+p/elements/p/a") != expected {
			t.Errorf("%s: %s", out, result)
		}
	}
}

func TestUseProtobuf(t *testing.T) {
	directory := testtree.Write(t, t.TempDir(), map[string]string{"google/protobuf/any.proto": ""})
	result := adjusted(t, newConversion(), "genrule(\n    name = \"a\",\n    cmd = \"protoc -I /missing -I "+directory+" a.proto\",\n)\n")
	for _, part := range []string{
		`cmd = "protoc -I /missing -I $$(p=$(execpath @protobuf//src/google/protobuf:any.proto); echo $${p%/google/protobuf/*}) a.proto"`,
		`"@protobuf//src/google/protobuf:wrappers.proto"`,
	} {
		if !strings.Contains(result, part) {
			t.Errorf("there is no %s in %s", part, result)
		}
	}
}

func TestUseCompiler(t *testing.T) {
	const label = `srcs = [ "@bazel_tools//tools/cpp:current_cc_toolchain", ]`
	for command, expected := range map[string]bool{"nvcc -ccbin $(CC) a.cu": true, "$(CCC) a.c": false} {
		result := adjusted(t, newConversion(), "genrule(\n    name = \"a\",\n    cmd = \""+command+"\",\n)\n")
		if strings.Contains(strings.Join(strings.Fields(result), " "), label) != expected {
			t.Errorf("%s: %s", command, result)
		}
	}
}

func TestUsePrefixes(t *testing.T) {
	c := newConversion()
	c.Prefixes = map[string]string{"/tmp/tools": "@@x+tools//:BUILD.bazel"}
	for command, expected := range map[string]string{
		"python3 /tmp/tools/a.py --lib=/tmp/tools/lib": "python3 external/x+tools/prefix/a.py --lib=external/x+tools/prefix/lib",
		"/tmp/tools/a b":                         "external/x+tools/prefix/a b",
		"/tmp/toolsets/a":                        "",
		`root=\"$$PWD\"; cd b && /tmp/tools/a b`: `root=\"$$PWD\"; cd b && $$root/external/x+tools/prefix/a b`,
	} {
		result := adjusted(t, c, "genrule(\n    name = \"a\",\n    cmd = \""+command+"\",\n)\n")
		if expected == "" {
			if !strings.Contains(result, command) || strings.Contains(result, ":prefix") {
				t.Errorf("%s: %s", command, result)
			}
		} else if !strings.Contains(result, expected+`"`) || !strings.Contains(result, `"@@x+tools//:prefix"`) {
			t.Errorf("%s: %s", command, result)
		}
	}
}

func TestUseCMake(t *testing.T) {
	directory := testtree.Write(t, t.TempDir(), map[string]string{"cmake": ""})
	if err := os.Chmod(directory+"/cmake", 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", directory)
	lines := buildfile.Lines{"genrule(\n", `    cmd = "root=\"$$PWD\"; cd a && ` + directory + `/cmake -E true; ` + directory + `/cmakes",` + "\n", ")\n"}
	if err := useCMake(lines); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lines[1], "cd a && $$root/$(execpath @converter_tools//:cmake/bin/cmake) -E true; "+directory+"/cmakes") {
		t.Error(lines[1])
	}
}

func TestUmbrellas(t *testing.T) {
	t.Chdir(t.TempDir())
	c := newConversion()
	c.manifest = testtree.Write(t, ".", map[string]string{"manifest.json": `{"elements": [
		{"umbrella_label": "//umbrella/a:all", "umbrella_deps": ["@a//:x"]}, {"name": "other"}]}`}) + "/manifest.json"
	if err := c.writeUmbrellas(); err != nil {
		t.Fatal(err)
	}
	if file := testtree.Read(t, "umbrella/a")[buildfile.Name]; !strings.Contains(file, `"@a//:x"`) ||
		!strings.Contains(file, "repository_includes(\n    name = \"all_includes\"") || !strings.Contains(file, `":all_includes"`) {
		t.Error(file)
	}
	result := adjusted(t, c, `cc_library(
    name = "l",
    deps = [
        "@a//:x",
        "@a//:private",
        "@a//:hidden",
        "@b//:y",
        "@b//:y",
    ],
)
`)
	if expected := `cc_library(
    name = "l",
    deps = [
        "@a//:x",
        "//umbrella/a:all",
        "@b//:y",
    ],
)
`; result != expected {
		t.Error(result)
	}
}

func TestExtraDeps(t *testing.T) {
	t.Chdir(testtree.Write(t, t.TempDir(), map[string]string{"elements/p/d/" + buildfile.Name: `cc_library(
    name = "a",
)

cc_library(
    name = "b",
    deps = [":a"],
)
`}))
	fakeCMake(t)
	c := newConversion()
	c.project = "elements/p"
	c.root, _ = filepath.Abs(c.project)
	c.ExtraDeps = map[string][]string{"//elements/p/d:b": {"@x//:y"}}
	if err := c.adjustBuildFiles(); err != nil {
		t.Fatal(err)
	}
	if file := testtree.Read(t, "elements/p/d")[buildfile.Name]; strings.Count(file, "@x//:y") != 1 || strings.Index(file, "@x//:y") < strings.Index(file, `"b"`) {
		t.Error(file)
	}
	c.ExtraDeps = map[string][]string{"//elements/p:b": nil}
	if err := c.adjustBuildFiles(); err == nil {
		t.Error("expected an error for a target that doesn't exist")
	}
}
