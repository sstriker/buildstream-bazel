package compilers

import (
	"encoding/json"
	"io"
	"os"
	"reflect"
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestNewCandidate(t *testing.T) {
	for _, test := range []struct {
		name, target string
		want         candidate
		ok           bool
	}{
		{"/usr/bin/gcc-13", "/usr/bin/gcc-13", candidate{"/usr/bin/gcc-13", "", "a.bst", false}, true},
		{"/cross/bin/i686-linux-gnu-g++", "/cross/bin/i686-linux-gnu-g++", candidate{"/cross/bin/i686-linux-gnu-g++", "i686-linux-gnu", "a.bst", false}, true},
		{"/usr/bin/cc", "/usr/bin/clang-20", candidate{"/usr/bin/cc", "", "a.bst", true}, true},
		{"/usr/bin/gcc-ar", "/usr/bin/gcc-ar", candidate{}, false},
		{"/usr/share/bash-completion/completions/gcc", "/usr/share/bash-completion/completions/gcc", candidate{}, false},
	} {
		got, ok := newCandidate(test.name, test.target, "a.bst")
		if ok != test.ok || got != test.want {
			t.Errorf("%s: got %v and %v", test.name, got, ok)
		}
	}
}

func TestChoose(t *testing.T) {
	seed := []candidate{{"/usr/bin/cc", "", "seed.bst", false}, {"/usr/bin/gcc", "", "seed.bst", false}}
	stage := []candidate{{"/cross/bin/x86_64-linux-gnu-gcc", "x86_64-linux-gnu", "stage1.bst", false}}
	final := []candidate{{"/usr/bin/gcc", "", "gcc.bst", false}}
	clang := []candidate{{"/usr/bin/clang", "", "llvm.bst", true}}
	all := func(lists ...[]candidate) (result []candidate) {
		for _, list := range lists {
			result = append(result, list...)
		}
		return result
	}
	for name, test := range map[string]struct {
		command    string
		candidates []candidate
		drivers    []string
		owner      string
		others     []string
	}{
		"none":           {"make", nil, nil, "", []string{}},
		"cross compiler": {"./configure --host=x86_64-linux-gnu", all(seed, stage), []string{"/cross/bin/x86_64-linux-gnu-gcc"}, "stage1.bst", []string{"seed.bst"}},
		"its full name":  {"make CC=x86_64-linux-gnu-gcc", all(seed, stage), []string{"/cross/bin/x86_64-linux-gnu-gcc"}, "stage1.bst", []string{"seed.bst"}},
		"not mentioned":  {"make LIBDIR=/usr/lib/aarch64-linux-gnu", all(seed, stage), []string{"/usr/bin/cc", "/usr/bin/gcc"}, "seed.bst", []string{"stage1.bst"}},
		"only that one":  {"make", stage, []string{"/cross/bin/x86_64-linux-gnu-gcc"}, "stage1.bst", []string{}},
		"last one":       {"make", all(final, seed), []string{"/usr/bin/gcc"}, "gcc.bst", []string{"seed.bst"}},
		"GCC and Clang":  {"make", all(clang, final), []string{"/usr/bin/gcc"}, "gcc.bst", []string{}},
		"Clang":          {"make", clang, []string{"/usr/bin/clang"}, "llvm.bst", []string{}},
	} {
		element := &bstbuild.Element{
			Commands: []string{test.command},
			Order:    []string{"seed.bst", "stage1.bst", "gcc.bst", "llvm.bst"},
		}
		drivers, owner, others := choose(element, test.candidates)
		if !reflect.DeepEqual(drivers, test.drivers) || owner != test.owner || !reflect.DeepEqual(others, test.others) {
			t.Errorf("%s: got %v of %s, and %v", name, drivers, owner, others)
		}
	}
}

// TestInterfaces is about what it finds out without running anything.
func TestInterfaces(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	artifacts := map[string]*artifact.Artifact{}
	for name, placeholders := range map[string]string{
		"gcc.bst": `{"usr/bin/gcc": "program"}`, "libc.bst": `{"usr/lib/crt1.o": "library"}`, "zlib.bst": `{"usr/lib/libz.so": "library"}`,
	} {
		var files map[string]string
		check(t, json.Unmarshal([]byte(placeholders), &files))
		for file := range files {
			tree, err := artifact.NewTree(root + "/" + name + "/files")
			check(t, err)
			full, err := tree.Locate(file)
			check(t, err)
			check(t, os.WriteFile(full, nil, 0o644))
		}
		for file, text := range map[string]string{
			"placeholders.json": placeholders, "public.json": `{"integration-commands": []}`,
			"tree.json": `{"directories": [], "links": {}}`, "uses.json": `[]`,
		} {
			check(t, os.WriteFile(root+"/"+name+"/"+file, []byte(text), 0o644))
		}
		var err error
		artifacts[name], err = artifact.Load(root + "/" + name)
		check(t, err)
	}
	for name, test := range map[string]struct {
		layout []string
		want   []string
	}{
		"compiler": {[]string{"libc.bst", "zlib.bst", "gcc.bst"}, []string{"gcc.bst", "libc.bst"}},
		"none":     {[]string{"zlib.bst"}, nil},
	} {
		check(t, os.RemoveAll("stage"))
		check(t, os.RemoveAll("output"))
		check(t, os.RemoveAll("result"))
		check(t, os.Mkdir("output", 0o755))
		element := &bstbuild.Element{Type: "compiler", Layout: []bstbuild.Location{{Directory: "/", Elements: test.layout}}, Order: test.layout}
		inSandbox := map[string]*artifact.Artifact{}
		for _, name := range test.layout {
			inSandbox[name] = artifacts[name]
		}
		b, err := bstbuild.New(element, bstbuild.Paths{Output: root + "/output"}, inSandbox, io.Discard)
		check(t, err)
		got, err := b.Execute(Inspect)
		check(t, err)
		if !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: needs %v", name, got)
		}
		if test.want != nil {
			continue
		}
		data, err := os.ReadFile("output/files/compiler.json")
		check(t, err)
		var output Compiler
		check(t, json.Unmarshal(data, &output))
		if string(output.Toolchain) != "null" || len(output.Others) > 0 {
			t.Errorf("%s: got %s", name, data)
		}
	}
}
