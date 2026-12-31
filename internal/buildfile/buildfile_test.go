package buildfile

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/bazelbuild/buildtools/build"

	"github.com/sstriker/buildstream-bazel/internal/testtree"
)

// expectContains fails unless a text has all of these.
func expectContains(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Errorf("there is no %q in:\n%s", part, text)
		}
	}
}

func lines(text string) Lines {
	return strings.SplitAfter(text, "\n")
}

func TestUseSandbox(t *testing.T) {
	l := lines(`genrule(
    name = "a",
    srcs = [
        "a.y",
        "b.y",
    ],
    outs = ["a.c"],
    cmd = "bison $(SRCS) -o '$@'",
)

genrule(
    name = "copy",
    srcs = ["a"],
    outs = ["b"],
    cmd = "cp $< $@",
)

genrule(
    name = "both",
    outs = ["c"],
    cmd = "cp a b && generate",
)

cargo_build_script(
    name = "plain",
    deps = ["@crates//:cc"],
)

cargo_build_script(
    name = "finds",
    deps = [
        "@crates//:cc",
        "@crates//:pkg-config",
    ],
)
`)
	if err := l.UseSandbox("sandbox_x"); err != nil {
		t.Fatal(err)
	}
	result := strings.Join(l, "")
	expectContains(t, result,
		// Files that get added to srcs are not for the command.
		`cmd = "$(execpath @sandbox_x//:enter.sh) /bin/sh -e -c 'bison $(execpaths a.y) $(execpaths b.y) -o '\\''$@'\\'''",`,
		`    cmd = "cp $< $@",`,
		`/bin/sh -e -c 'cp a b && generate'",`,
	)
	if n := strings.Count(result, `"@sandbox_x//:files"`); n != 3 {
		t.Errorf("%d rules have the sandbox, instead of 3:\n%s", n, result)
	}
	if n := strings.Count(result, "CARGO_BUILD_SCRIPT_WRAPPER"); n != 1 {
		t.Errorf("%d build scripts run in the sandbox, instead of 1", n)
	}
	if _, err := build.ParseBuild(Name, []byte(result)); err != nil {
		t.Error(err)
	}
	if err := lines("genrule(\n    name = \"a\",\n)\n").UseSandbox("x"); err == nil {
		t.Error("a genrule without a command is no error")
	}
}

func TestWriteHeaders(t *testing.T) {
	directory := t.TempDir()
	l := lines(`write_file(
    name = "config",
    out = "include/config.h",
    content = [
        "#define A \"b\"",
        "",
    ],
)

write_file(
    name = "text",
    out = "a.txt",
    content = ["a"],
)
`)
	if err := l.WriteHeaders(directory); err != nil {
		t.Fatal(err)
	}
	if files := testtree.Read(t, directory); !maps.Equal(files, map[string]string{"include/config.h": "#define A \"b\"\n"}) {
		t.Errorf("wrote %q", files)
	}
	result := strings.Join(l, "")
	expectContains(t, result, `exports_files(["include/config.h"])`, `name = "config",`, `out = "a.txt"`)
	if strings.Contains(result, "#define") {
		t.Errorf("still has the header: %s", result)
	}
}

func TestDeleteForeign(t *testing.T) {
	root := testtree.Write(t, t.TempDir(), map[string]string{
		"BUILD": "a", "a/BUILD.bazel": "b", "a/BUILD/file": "c", "a/build": "d", "MODULE.bazel": "e",
	})
	if err := DeleteForeign(root); err != nil {
		t.Fatal(err)
	}
	if files := testtree.Read(t, root); !maps.Equal(files, map[string]string{"a/BUILD/file": "c", "a/build": "d"}) {
		t.Errorf("left %q", files)
	}
}

// large returns a BUILD file of targets that have the same headers.
func large(targets int) string {
	headers := ""
	for i := range 40 {
		headers += fmt.Sprintf("        \"include/header%d.h\",\n", i)
	}
	text := "load(\"@rules_cc//cc:defs.bzl\", \"cc_library\")\nload(\"@bazel_skylib//rules:write_file.bzl\", \"write_file\")\n\npackage(default_visibility = [\"//visibility:public\"])\n"
	for i := range targets {
		text += fmt.Sprintf("\ncc_library(\n    name = \"t%d\",\n    srcs = [\n        \"t%d.c\",\n%s    ],\n)\n", i, i, headers)
	}
	return text + "\nwrite_file(\n    name = \"w\",\n    out = \"w.txt\",\n    content = [\n" + strings.Repeat("        \"a line \\\"é\\\"\",\n", 500) + "    ],\n)\n"
}

func compacted(t *testing.T, text string, maximum limits) map[string]string {
	t.Helper()
	directory := testtree.Write(t, t.TempDir(), map[string]string{Name: text})
	if err := compact(directory, maximum); err != nil {
		t.Fatal(err)
	}
	files := testtree.Read(t, directory)
	for name, content := range files {
		var err error
		switch {
		case name == Name:
			_, err = build.ParseBuild(name, []byte(content))
		case strings.HasSuffix(name, ".bzl"):
			_, err = build.ParseBzl(name, []byte(content))
		}
		if err != nil {
			t.Errorf("%s: %s", name, err)
		}
	}
	return files
}

func TestCompact(t *testing.T) {
	text := large(30)

	if files := compacted(t, text, limits{len(text), 1000}); files[Name] != text || len(files) != 1 {
		t.Error("changes a file that isn't too large")
	}

	files := compacted(t, text, limits{len(text) - 1, 1000})
	if n := strings.Count(files[Name], "include/header7.h"); n != 1 {
		t.Errorf("a header that all targets have is there %d times", n)
	}
	for i := range 30 {
		expectContains(t, files[Name], fmt.Sprintf("name = \"t%d\"", i), fmt.Sprintf("\"t%d.c\"", i))
	}

	// Those that refer to a variable can't be in another file, so without these.
	const maximum = 2000
	files = compacted(t, strings.ReplaceAll(text, "include/", "include"), limits{maximum, maximum})
	all := strings.Join(slices.Collect(maps.Values(files)), "")
	for i := range 30 {
		if n := strings.Count(all, fmt.Sprintf("name = \"t%d\"", i)); n != 1 {
			t.Errorf("there are %d targets t%d", n, i)
		}
	}
	found := false
	for name, content := range files {
		found = found || !strings.HasSuffix(name, ".bzl") && name != Name && strings.Contains(content, "a line \"é\"\na line")
	}
	if !found {
		t.Errorf("the content of the text file isn't in a file: %q", slices.Collect(maps.Keys(files)))
	}
}

func TestReadWithoutNewline(t *testing.T) {
	directory := testtree.Write(t, t.TempDir(), map[string]string{Name: "a\nb"})
	l, err := Read(directory + "/" + Name)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Write(directory + "/" + Name); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(directory + "/" + Name); err != nil || string(data) != "a\nb" {
		t.Errorf("%q, %v", data, err)
	}
}
