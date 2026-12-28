package main

import (
	"archive/tar"
	"bytes"
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// create writes a layer from headers, of which directories and links need a type.
func create(t *testing.T, name string, members ...tar.Header) layer {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, h := range members {
		data := h.Uname // Has the content.
		h.Uname, h.Size = "", int64(len(data))
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if err := errors.Join(w.WriteHeader(&h), writeString(w, data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(w.Close(), os.WriteFile(name, b.Bytes(), 0o644)); err != nil {
		t.Fatal(err)
	}
	return layer{Archive: name}
}

func writeString(w *tar.Writer, s string) error {
	_, err := w.Write([]byte(s))
	return err
}

func dir(name string) tar.Header { return tar.Header{Typeflag: tar.TypeDir, Name: name, Mode: 0o755} }
func file(name, data string) tar.Header {
	return tar.Header{Typeflag: tar.TypeReg, Name: name, Uname: data}
}
func linkTo(name, target string) tar.Header {
	return tar.Header{Typeflag: tar.TypeSymlink, Name: name, Linkname: target}
}

func base(t *testing.T) layer {
	t.Helper()
	t.Chdir(t.TempDir())
	return create(t, "base.tar",
		dir("etc"), file("etc/passwd", "www:x:33:34::/:/bin/sh\n"), file("etc/group", "web:x:35:\n"),
		dir("usr/"), dir("usr/lib/"), linkTo("lib", "usr/lib"), dir("srv/"), file("srv/a", "old"))
}

type entry struct {
	mode        int64
	user, group int
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestCopy(t *testing.T) {
	step := "build"
	for name, test := range map[string]struct {
		action action
		want   map[string]entry
	}{
		"directories get the mode and owner": {
			action{Path: "/new/dir/", Source: "/x*", Owner: "www", Mode: 0o700},
			map[string]entry{"new": {0o700, 33, 33}, "new/dir": {0o700, 33, 33}, "new/dir/x1": {0o700, 33, 33}, "new/dir/x2": {0o700, 33, 33}},
		},
		"to a file": {
			action{Path: "/opt/b", Source: "/x1", Owner: "www:web"},
			map[string]entry{"opt": {0o755, 33, 35}, "opt/b": {0o644, 33, 35}},
		},
		"to a directory without a slash": {
			action{Path: "/srv", Source: "/x1"},
			map[string]entry{"srv/x1": {0o644, 0, 0}},
		},
		"through a link": {
			action{Path: "/lib/", Source: "/d"},
			map[string]entry{"usr/lib/e": {0o755, 0, 0}, "usr/lib/e/f": {0o644, 0, 0}},
		},
		"with exclusions": {
			action{Path: "/", Source: "/", Exclude: []string{"x?", "d/**/f"}},
			map[string]entry{"d": {0o755, 0, 0}, "d/e": {0o755, 0, 0}},
		},
		"from another step, whose directories replace the metadata": {
			action{Path: "/", Source: "/latest", Step: &step},
			map[string]entry{"srv": {0o750, 6, 0}, "srv/b": {0o644, 0, 0}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := base(t)
			files := map[string]string{"x1": "context/x1", "x2": "context/x2", "d/e/f": "context/d/e/f"}
			for _, f := range files {
				must(t, os.MkdirAll(filepath.Dir(f), 0o755))
				must(t, os.WriteFile(f, nil, 0o644))
			}
			context, err := json.Marshal(files)
			must(t, err)
			from := create(t, "step.tar", dir("out/"), tar.Header{Typeflag: tar.TypeDir, Name: "out/srv/", Mode: 0o750, Uid: 6},
				file("out/srv/b", "b"), linkTo("latest", "out"))
			test.action.Kind, test.action.Contents, test.action.Wildcard = "copy", true, true
			must(t, copyFiles(&options{
				Actions: []action{test.action}, Context: context, Layers: []layer{b}, Output: "out.tar",
				Sources: map[string][]layer{step: {from}}}))
			members, err := readIndex(layer{Archive: "out.tar"})
			must(t, err)
			got := map[string]entry{}
			for _, m := range members {
				got[normalize(m.Name)] = entry{m.Mode, m.User, m.Group}
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Errorf("got  %v\nwant %v", got, test.want)
			}
		})
	}
}

func TestCopyFails(t *testing.T) {
	b := base(t)
	must(t, os.WriteFile("x", nil, 0o644))
	for _, a := range []action{
		{Kind: "copy", Path: "/a", Source: "/missing"},
		{Kind: "copy", Path: "/a", Source: "/missing*", Wildcard: true},
		{Kind: "copy", Path: "/a", Source: "/x", Owner: "nobody"},
		{Kind: "rm", Path: "/a"},
	} {
		if copyFiles(&options{Actions: []action{a}, Context: json.RawMessage(`{"x":"x"}`), Layers: []layer{b}, Output: "out.tar"}) == nil {
			t.Errorf("%+v: no error", a)
		}
	}
}

func TestUnpack(t *testing.T) {
	b := base(t)
	create(t, "a.tar", dir("d/"), file("d/f", "data"), linkTo("d/l", "f"))
	must(t, copyFiles(&options{
		Actions: []action{{Kind: "copy", Path: "/lib/", Source: "/a.tar", Unpack: true}},
		Context: json.RawMessage(`{"a.tar":"a.tar"}`), Layers: []layer{b}, Output: "out.tar"}))
	result, err := readTree(b, layer{Archive: "out.tar"})
	must(t, err)
	if data, err := result["usr/lib/d/f"].content.read(); err != nil || string(data) != "data" {
		t.Errorf("got %s, %v", data, err)
	}
}

func TestWhiteouts(t *testing.T) {
	b := base(t)
	top := create(t, "top.tar", file("etc/.wh.passwd", ""), file("srv/b", "b"), file("srv/.wh..wh..opq", ""), file("lib/c", "c"))
	nodes, err := readTree(b, top)
	must(t, err)
	for p, want := range map[string]bool{"etc/passwd": false, "etc/group": true, "srv/a": false, "srv/b": true} {
		if (nodes[p] != nil) != want {
			t.Errorf("%s: want %t", p, want)
		}
	}
	must(t, extract([]layer{b, top}, "root", false))
	for directory, want := range map[string][]string{"root/etc": {"group"}, "root/srv": {"b"}, "root/usr/lib": {"c"}} {
		entries, err := os.ReadDir(directory)
		must(t, err)
		got := []string{}
		for _, e := range entries {
			got = append(got, e.Name())
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", directory, got, want)
		}
	}
}

// Layers come from registries, so shouldn't be able to create any other files.
func TestExtractStaysInside(t *testing.T) {
	t.Chdir(t.TempDir())
	outside, err := filepath.Abs("outside")
	must(t, err)
	l := create(t, "l.tar", linkTo("up", outside), file("up/a", ""), file("../../b", ""), linkTo("d", "../../.."), file("d/c", ""),
		file("up/.wh.kept", ""))
	must(t, os.MkdirAll("outside", 0o755))
	must(t, os.WriteFile("outside/kept", nil, 0o644))
	must(t, os.Mkdir("x", 0o755))
	must(t, extract([]layer{l}, "x/root", false))
	if entries, err := os.ReadDir("outside"); err != nil || len(entries) != 1 {
		t.Errorf("outside has %v, %v", entries, err)
	}
	for _, name := range []string{"x/root/b", "x/root/c", "x/root" + outside + "/a"} {
		if _, err := os.Stat(name); err != nil {
			t.Error(err)
		}
	}
}

func TestLayersAreReproducible(t *testing.T) {
	b := base(t)
	var results [][]byte
	for range 5 {
		nodes, err := readTree(b)
		must(t, err)
		must(t, writeLayer("out.tar", nodes))
		data, err := os.ReadFile("out.tar")
		must(t, err)
		results = append(results, data)
	}
	for _, r := range results[1:] {
		if !bytes.Equal(r, results[0]) {
			t.Fatal("The same nodes yield different layers")
		}
	}
}

func TestRootFS(t *testing.T) {
	b := base(t)
	links := create(t, "links.tar", linkTo("usr/lib/dangling", "nothing"), linkTo("usr/lib/up", ".."),
		linkTo("usr/lib/passwd", "/etc/passwd"), linkTo("usr/through", "/lib/passwd"))
	must(t, writeRootFS(&options{Layers: []layer{b, links}, Links: "links.json", Output: "root"}))
	got := map[string]string{}
	must(t, readJSON("links.json", &got))
	if names := slices.Sorted(maps.Keys(got)); !slices.Equal(names, []string{"lib", "usr/lib/dangling", "usr/lib/up"}) {
		t.Errorf("got %v", names)
	}
	for name, want := range map[string]string{"usr/lib/passwd": "../../etc/passwd", "usr/through": "lib/passwd"} {
		if target, err := os.Readlink("root/" + name); err != nil || target != want {
			t.Errorf("%s: got %s, %v", name, target, err)
		}
	}
}

func TestExcluded(t *testing.T) {
	for _, test := range []struct {
		pattern, path string
		want          bool
	}{
		{"*.md", "a.md", true}, {"*.md", "b/a.md", false}, {"**/*.md", "a.md", true}, {"**/*.md", "b/c/a.md", true},
		{"build/**", "build/a/b", true}, {"build/**", "builds/a", false}, {"a?c", "abc", true}, {"a+c", "aac", false},
		{"** !src/** src/*.o", "src/a", false}, {"** !src/** src/*.o", "src/a.o", true}, {"** !src/** src/*.o", "b", true},
	} {
		if got := excluded(test.path, strings.Fields(test.pattern)); got != test.want {
			t.Errorf("%s, %s: got %t", test.pattern, test.path, got)
		}
	}
}

func TestNarrow(t *testing.T) {
	text := func(s string) *node { return &node{kind: regular, mode: 0o644, content: content{data: []byte(s)}} }
	const code = "#include <a.h>\nint main() {}\n  #  include \"b.h\"\n"
	files := tree{
		"CMakeLists.txt":     text("try_compile(A b SOURCES checks/try.c)\nadd_library(l a.c)\ncheck_it(\"has_${x}.cc\")\nfile(READ v.c)"),
		"a.c":                text(code),
		"checks/try.c":       text(code),
		"has_thing.cc":       text(code),
		"cmake/module.c":     text(code),
		"a.h":                text(code),
		".git/HEAD":          text("ref"),
		"doc/github.com.txt": text("git"),
	}
	want := map[string]string{".git/HEAD": "-", "a.c": "#include <a.h>\n  #  include \"b.h\"\n"}
	narrowed := maps.Clone(files)
	must(t, narrow(narrowed))
	for name, n := range files {
		expected := string(n.content.data)
		if w, ok := want[name]; ok {
			expected = w
		}
		got := "-"
		if narrowed[name] != nil {
			got = string(narrowed[name].content.data)
		}
		if got != expected {
			t.Errorf("%s: got %q, want %q", name, got, expected)
		}
	}
	files["version.cmake"] = text("execute_process(COMMAND git describe)")
	must(t, narrow(files))
	if files[".git/HEAD"] == nil {
		t.Error("The project uses Git, but its repository is gone")
	}
}

// testProgram is what this has as an argument if it runs in a sandbox. With
// CGO_ENABLED=0 this is static, so an image doesn't need to have anything else.
const testProgram = "test-program"

func TestMain(m *testing.M) {
	if len(os.Args) > 2 {
		switch os.Args[1] {
		case enterSandbox:
			main()
			return
		case testProgram:
			if err := inTestProgram(os.Args[2]); err != nil {
				println(err.Error())
				os.Exit(3)
			}
			return
		}
	}
	os.Exit(m.Run())
}

func inTestProgram(operation string) error {
	if operation == "fail" {
		return errors.New("as expected")
	}
	f, err := os.OpenFile("srv/a", os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	// Not by means of the package net, with which this program wouldn't be static.
	socket, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		return err
	}
	if err := syscall.Connect(socket, &syscall.SockaddrInet4{Port: 1, Addr: [4]byte{127, 0, 0, 1}}); err != syscall.ENETUNREACH {
		return fmt.Errorf("the network is accessible: %w", err)
	}
	name, err := os.Hostname()
	return errors.Join(
		err, writeTo(f, name), f.Close(),
		os.Remove("etc/passwd"),
		os.Link("srv/a", "srv/b"),
		os.Chown("srv/a", 5, 5),
		os.WriteFile("/tmp/cache/c", nil, 0o644),
		os.RemoveAll("usr"), os.Mkdir("usr", 0o700),
	)
}

func writeTo(f *os.File, s string) error {
	_, err := f.WriteString(s)
	return err
}

func TestRun(t *testing.T) {
	if err := exec.Command("unshare", "--user", "--map-root-user", "--mount", "true").Run(); err != nil {
		t.Skip("no user namespaces: ", err)
	}
	self, err := os.ReadFile("/proc/self/exe")
	must(t, err)
	if program, err := elf.NewFile(bytes.NewReader(self)); err != nil || program.Section(".interp") != nil {
		t.Skip("needs CGO_ENABLED=0, so that this program is static")
	}
	b := base(t)
	tools := create(t, "tools.tar", dir("bin/"), tar.Header{Typeflag: tar.TypeReg, Name: "bin/program", Mode: 0o755, Uname: string(self)})
	run := func(operation string) error {
		return runCommand(&options{Layers: []layer{b, tools}, Output: "out.tar", Step: step{
			Args: []string{"program", testProgram, operation}, Env: []string{"PATH=/bin"}, Temporary: []string{"/tmp/cache"}}})
	}
	must(t, run("change"))
	result, err := readTree(b, layer{Archive: "out.tar"})
	must(t, err)
	if data, err := result["srv/a"].content.read(); err != nil || string(data) != "oldlocalhost" {
		t.Errorf("srv/a has %q, %v", data, err)
	}
	if result["srv/a"] != result["srv/b"] {
		t.Error("srv/b is not a hard link")
	}
	if result["usr"].mode != 0o700 {
		t.Errorf("usr has mode %o", result["usr"].mode)
	}
	for _, name := range []string{"etc/passwd", "usr/lib", "tmp", "tmp/cache", "dev", "proc"} {
		if result[name] != nil {
			t.Errorf("%s exists", name)
		}
	}
	var status *exec.ExitError
	if err := run("fail"); !errors.As(err, &status) || status.ExitCode() != 3 {
		t.Errorf("got %v", err)
	}
}
