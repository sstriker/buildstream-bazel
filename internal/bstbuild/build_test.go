package bstbuild

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/sandbox"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func parseElement(t *testing.T, text string) *Element {
	t.Helper()
	var element Element
	check(t, json.Unmarshal([]byte(text), &element))
	return &element
}

// run builds an element in the current directory, and returns its artifact.
func run(t *testing.T, name, text string, paths Paths, artifacts map[string]*artifact.Artifact) *artifact.Artifact {
	t.Helper()
	element := parseElement(t, text)
	directory := t.TempDir()
	t.Chdir(directory)
	paths.Output = directory + "/" + name
	check(t, os.Mkdir(paths.Output, 0o755))
	b, err := New(element, paths, artifacts, io.Discard)
	check(t, err)
	needed, err := b.Execute(kinds[element.Type])
	check(t, err)
	if len(needed) > 0 {
		t.Fatalf("%s needs %v", name, needed)
	}
	a, err := artifact.Load(paths.Output)
	check(t, err)
	return a
}

func files(t *testing.T, a *artifact.Artifact) []string {
	t.Helper()
	result, err := a.Files()
	check(t, err)
	return result
}

func TestImportFilterStack(t *testing.T) {
	sources := t.TempDir()
	check(t, os.MkdirAll(sources+"/0/local/include", 0o755))
	check(t, os.WriteFile(sources+"/0/local/include/a.h", []byte("header"), 0o644))
	check(t, os.WriteFile(sources+"/0/local/a.txt", []byte("text"), 0o644))
	imported := run(t, "import", `{
		"type": "import", "source": "/", "target": "/usr",
		"sources": [{"kind": "local", "path": "files"}],
		"public": {"split-rules": {"devel": ["/usr/include/**"]}, "environment": {}, "integration-commands": ["true"]}
	}`, Paths{Sources: sources}, nil)
	if got := files(t, imported); !reflect.DeepEqual(got, []string{"usr/a.txt", "usr/include/a.h"}) {
		t.Errorf("the import has %v", got)
	}
	if got := imported.IntegrationCommands(); !reflect.DeepEqual(got, []string{"true"}) {
		t.Errorf("the import has integration commands %v", got)
	}
	filtered := run(t, "filter", `{
		"type": "filter", "include": ["devel"], "layout": [["/", ["import.bst"]]],
		"public": {"split-rules": {}, "environment": {}, "integration-commands": []}
	}`, Paths{}, map[string]*artifact.Artifact{"import.bst": imported})
	if got := files(t, filtered); !reflect.DeepEqual(got, []string{"usr/include/a.h"}) {
		t.Errorf("the filter has %v", got)
	}
	stack := run(t, "stack", `{"type": "stack", "public": {}}`, Paths{}, nil)
	if got := files(t, stack); len(got) > 0 {
		t.Errorf("the stack has %v", got)
	}
}

func TestQuote(t *testing.T) {
	for text, want := range map[string]string{"a-b": "a-b", "a b": "'a b'", "it's": `'it'"'"'s'`, "": "''"} {
		if got := Quote(text); got != want {
			t.Errorf("Quote(%q) = %s instead of %s", text, got, want)
		}
	}
}

// createSandbox returns an artifact with a shell and what that needs.
func createSandbox(t *testing.T) *artifact.Artifact {
	t.Helper()
	if !sandbox.Available() {
		t.Skip("there are no namespaces")
	}
	root := t.TempDir() + "/root"
	for _, program := range []string{"/bin/sh", "/bin/cat"} {
		libraries, err := exec.Command("ldd", program).Output()
		if err != nil {
			t.Skip("ldd: ", err)
		}
		for _, name := range append(strings.Fields(string(libraries)), program) {
			if !strings.HasPrefix(name, "/") {
				continue
			}
			data, err := os.ReadFile(name)
			check(t, err)
			check(t, os.MkdirAll(root+name[:strings.LastIndex(name, "/")], 0o755))
			check(t, os.WriteFile(root+name, data, 0o755))
		}
	}
	output := t.TempDir()
	check(t, artifact.Collect(root, output, map[string]any{"environment": map[string]any{}}))
	a, err := artifact.Load(output)
	check(t, err)
	return a
}

const command = `{
	"type": "script", "directory": "/", "install-root": "/install", "commands": ["%s"],
	"layout": [["/", ["base.bst", "library.bst"]]],
	"public": {"environment": {"NAME": "value"}, "split-rules": {}, "integration-commands": []}
}`

func TestScriptRunsInSandbox(t *testing.T) {
	artifacts := map[string]*artifact.Artifact{
		"base.bst":    createSandbox(t),
		"library.bst": createLibrary(t, "actual"),
	}
	result := run(t, "script", strings.Replace(command, "%s", "cat /usr/library > /install/$NAME", 1), Paths{}, artifacts)
	if data, err := os.ReadFile(result.Path + "/files/value"); err != nil || string(data) != "actual" {
		t.Errorf("the output is %q, %v", data, err)
	}
}

// placeholder turns an artifact into an interface.
func placeholder(t *testing.T, a *artifact.Artifact) *artifact.Artifact {
	t.Helper()
	for name, content := range map[string]string{
		"placeholders.json": `{"usr/library": "library"}`, "uses.json": `["other.bst"]`, "files/usr/library": "",
	} {
		check(t, os.WriteFile(a.Path+"/"+name, []byte(content), 0o644))
	}
	result, err := artifact.Load(a.Path)
	check(t, err)
	return result
}

// Commands may notice that a placeholder exists, but not read it.
func TestPlaceholders(t *testing.T) {
	base := createSandbox(t)
	tracer := t.TempDir() + "/build-tracer"
	build := exec.Command("go", "build", "-o", tracer, "github.com/sstriker/buildstream-bazel/cmd/build-tracer")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Skipf("building build-tracer: %v\n%s", err, output)
	}
	for _, test := range []struct {
		command string
		needed  []string
	}{
		{"[ -e /usr/library ]", nil},
		{"cat /usr/library", []string{"library.bst"}},
		{"cat /bin/empty", nil},
	} {
		library := placeholder(t, createLibrary(t, ""))
		artifacts := map[string]*artifact.Artifact{"base.bst": base, "library.bst": library}
		// It is the same file where these get identified by their contents.
		check(t, os.RemoveAll(base.Path+"/files/bin/empty"))
		check(t, os.Link(library.Path+"/files/usr/library", base.Path+"/files/bin/empty"))
		directory := t.TempDir()
		t.Chdir(directory)
		check(t, os.Mkdir("artifact", 0o755))
		b, err := New(parseElement(t, strings.Replace(command, "%s", test.command, 1)), Paths{Output: directory + "/artifact", Tracer: tracer}, artifacts, t.Output())
		check(t, err)
		if needed, err := b.Execute(kinds["script"]); err != nil || !reflect.DeepEqual(needed, test.needed) {
			t.Errorf("%s needs %v instead of %v (%v)", test.command, needed, test.needed, err)
		}
	}
}

// The sandbox has another library by the name of the placeholder, which programs load.
func TestPlaceholderOfLoadedLibrary(t *testing.T) {
	base := createSandbox(t)
	tracer := t.TempDir() + "/build-tracer"
	build := exec.Command("go", "build", "-o", tracer, "github.com/sstriker/buildstream-bazel/cmd/build-tracer")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Skipf("building build-tracer: %v\n%s", err, output)
	}
	const name = "usr/libc.so.6"
	for _, test := range []struct {
		command string
		needed  []string
	}{
		{"cat /dev/null", nil},
		{"LD_LIBRARY_PATH=/usr cat /dev/null || true", []string{"library.bst"}},
	} {
		a := createLibrary(t, "")
		for file, content := range map[string]string{"placeholders.json": `{"` + name + `": "library"}`, "uses.json": "[]", "files/" + name: ""} {
			check(t, os.WriteFile(a.Path+"/"+file, []byte(content), 0o644))
		}
		library, err := artifact.Load(a.Path)
		check(t, err)
		directory := t.TempDir()
		t.Chdir(directory)
		check(t, os.Mkdir("artifact", 0o755))
		b, err := New(
			parseElement(t, strings.Replace(command, "%s", test.command, 1)), Paths{Output: directory + "/artifact", Tracer: tracer},
			map[string]*artifact.Artifact{"base.bst": base, "library.bst": library}, t.Output(),
		)
		check(t, err)
		if needed, err := b.Execute(kinds["script"]); err != nil || !reflect.DeepEqual(needed, test.needed) {
			t.Errorf("%s needs %v instead of %v (%v)", test.command, needed, test.needed, err)
		}
	}
}

func TestLoads(t *testing.T) {
	paths, failed := loads([]byte(`
	9:	file=libc.so.6 [0];  needed by sh [0]
	9:	file=libc.so.6 [0];  generating link map
	9:	calling init: /lib/libc.so.6
	9:	file=libc.so.6 [0];  needed by perl [0]
	9:	file=libc.so.6 [0];  generating link map
	9:	file=/opt/libempty.so [0];  dynamically loaded by perl [0]
`))
	if !reflect.DeepEqual(paths, names{"/lib/libc.so.6": true}) || !reflect.DeepEqual(failed, names{"/opt/libempty.so": true}) {
		t.Errorf("programs loaded %v, and failed to load %v", paths, failed)
	}
}

// Glibc is in the sandbox of GCC twice: one that programs use, and one to link with.
func TestFailedLinks(t *testing.T) {
	root := t.TempDir()
	check(t, os.MkdirAll(root+"/usr/lib64", 0o755))
	check(t, os.MkdirAll(root+"/sysroot/usr/lib64", 0o755))
	check(t, os.Symlink("usr/lib64", root+"/lib64"))
	check(t, os.Symlink("usr/lib64", root+"/sysroot/lib64"))
	library := func(names ...string) *artifact.Artifact {
		placeholders := map[string]string{}
		for _, name := range names {
			placeholders[name] = "library"
		}
		return &artifact.Artifact{Interface: &artifact.Interface{Placeholders: placeholders}}
	}
	b := &Build{
		Stage:   &artifact.Tree{Root: root},
		Element: parseElement(t, `{"layout": [["/", ["zlib.bst"]], ["/sysroot", ["glibc.bst"]]]}`),
		Artifacts: map[string]*artifact.Artifact{
			"glibc.bst": library("usr/lib64/libc.so", "usr/lib64/ld.so.2"), "zlib.bst": library("usr/lib64/libz.so"),
		},
	}
	for links, expected := range map[string]names{
		"sysroot \n-dynamic-linker\n/lib64/ld.so.2\n-lc\n":                           {},
		"sysroot \n-lc\n-lz\n":                                                       {"zlib.bst": true},
		"sysroot \n/lib64/libz.so\n":                                                 {"zlib.bst": true},
		"sysroot \n/sysroot/lib64/ld.so.2\n":                                         {"glibc.bst": true},
		"sysroot \n--sysroot=/sysroot\n-lc\n":                                        {"glibc.bst": true},
		"sysroot /sysroot\n-l:libc.so\n":                                             {"glibc.bst": true},
		"sysroot \n-L/sysroot/usr/lib64\n-lm\nsysroot \n-L/usr/lib64\n-lc\n":         {},
		"sysroot \n-L/sysroot/usr/lib64\n-lm\nsysroot /sysroot\n-L/usr/lib64\n-lc\n": {"glibc.bst": true},
	} {
		found := names{}
		b.FailedLinks(links, func(element, _ string) { found[element] = true })
		if !reflect.DeepEqual(found, expected) {
			t.Errorf("%q needs %v instead of %v", links, found, expected)
		}
	}
}

func TestFailedLibraries(t *testing.T) {
	root := t.TempDir()
	check(t, os.MkdirAll(root+"/usr/lib", 0o755))
	check(t, os.Symlink("usr/lib", root+"/lib"))
	isFailed := names{"libname.so": true, "/lib/gconv/A.so": true}.matcher(root)
	for name, expected := range map[string]bool{
		"/usr/lib/libname.so": true, "/other/libname.so": true, "/usr/lib/gconv/A.so": true, "/other/usr/lib/gconv/A.so": false, "/usr/lib/B.so": false,
	} {
		if isFailed(name) != expected {
			t.Errorf("%s doesn't result in %t", name, expected)
		}
	}
}

// The interface has a artifact.Marker instead of the contents of a header, without saying so.
func TestTrackNarrowed(t *testing.T) {
	base := createSandbox(t)
	for _, test := range []struct {
		content string
		tracked bool
	}{
		{artifact.Marker + "library.h\n", true},
		{"#define LIBRARY\n", false},
	} {
		library := createLibrary(t, test.content)
		library.Interface, library.Built = &artifact.Interface{}, false
		t.Chdir(t.TempDir())
		b, err := New(parseElement(t, command), Paths{Output: "artifact"}, map[string]*artifact.Artifact{"base.bst": base, "library.bst": library}, t.Output())
		check(t, err)
		check(t, b.StageDependencies())
		owners, err := b.Owners()
		check(t, err)
		check(t, b.TrackNarrowed(owners))
		if got := b.interfaces.isPlaceholder(b, "/usr/library"); got != test.tracked {
			t.Errorf("%q is a placeholder: %v", test.content, got)
		}
		if data, err := os.ReadFile(b.Stage.Root + "/usr/library"); err != nil || strings.HasPrefix(string(data), "#error") != test.tracked {
			t.Errorf("%q became %q, %v", test.content, data, err)
		}
	}
}

// Commands of elements that haven't been built can't run.
func TestIntegrateBuilt(t *testing.T) {
	base := createSandbox(t)
	for _, isBuilt := range []bool{false, true} {
		library := createLibrary(t, "")
		library.Interface, library.Built = &artifact.Interface{}, isBuilt
		library.Public["integration-commands"] = []any{"exit 3"}
		t.Chdir(t.TempDir())
		b, err := New(parseElement(t, command), Paths{Output: "artifact"}, map[string]*artifact.Artifact{"base.bst": base, "library.bst": library}, io.Discard)
		check(t, err)
		check(t, b.StageDependencies())
		if err := b.IntegrateBuilt(); (err != nil) != isBuilt {
			t.Errorf("built: %t, got %v", isBuilt, err)
		}
	}
}

func TestFailureOfCommand(t *testing.T) {
	artifacts := map[string]*artifact.Artifact{"base.bst": createSandbox(t), "library.bst": createLibrary(t, "")}
	t.Chdir(t.TempDir())
	var log bytes.Buffer
	b, err := New(parseElement(t, strings.Replace(command, "%s", "exit 3", 1)), Paths{Output: "artifact"}, artifacts, &log)
	check(t, err)
	if _, err := b.Execute(kinds["script"]); err == nil {
		t.Error("the failure of the command was ignored")
	}
	if artifact.Exists("artifact/tree.json") {
		t.Error("there is an artifact")
	}
}

func createLibrary(t *testing.T, content string) *artifact.Artifact {
	t.Helper()
	root, output := t.TempDir()+"/root", t.TempDir()
	check(t, os.MkdirAll(root+"/usr", 0o755))
	check(t, os.WriteFile(root+"/usr/library", []byte(content), 0o644))
	check(t, artifact.Collect(root, output, map[string]any{"environment": map[string]any{}}))
	a, err := artifact.Load(output)
	check(t, err)
	return a
}
