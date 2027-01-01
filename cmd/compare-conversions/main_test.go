package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/buildfile"
	"github.com/sstriker/buildstream-bazel/internal/buildgraph"
	"github.com/sstriker/buildstream-bazel/internal/testtree"
)

// The file of this repository must not have anything that the program doesn't know.
func TestReadCorpus(t *testing.T) {
	c, err := readCorpus("../../bonanza/MODULE.bazel")
	if err != nil {
		t.Fatal(err)
	}
	projects, err := c.selected([]string{"buildbox"})
	if err != nil {
		t.Fatal(err)
	}
	p := projects[0]
	if !p.InstallExport || !strings.HasSuffix(p.ImportsManifest, ".json") || len(p.ExtraDeps) == 0 {
		t.Errorf("got %+v", p)
	}
	for name := range p.Prefixes {
		if c.installations[name] == nil {
			t.Errorf("there is no installation of %s", name)
		}
	}
	if cuda := c.toolkits["cuda"]; cuda == nil || len(cuda.Components) == 0 || len(cuda.EmptyLibraries) == 0 {
		t.Errorf("got the toolkit %+v", cuda)
	}
	if _, err := c.selected([]string{"unknown"}); err == nil {
		t.Error("expected an error for an unknown project")
	}
}

func TestUnknownAttribute(t *testing.T) {
	root := testtree.Write(t, t.TempDir(), map[string]string{"MODULE.bazel": `corpus.project(name = "a", new = True)`})
	if _, err := readCorpus(root + "/MODULE.bazel"); err == nil {
		t.Error("expected an error")
	}
}

// tarOf returns an archive of files that have an x.
func tarOf(t *testing.T, names ...string) []byte {
	t.Helper()
	var archive bytes.Buffer
	w := tar.NewWriter(&archive)
	for _, name := range names {
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: 1}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return archive.Bytes()
}

func checksum(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestInstallToolkit(t *testing.T) {
	compiler := tarOf(t, "nvcc-1-archive/bin/nvcc")
	library := tarOf(t, "libx-2-archive/lib/libx.so.2", "libx-2-archive/lib/liby.a")
	list := fmt.Sprintf(`{"release": "1", "nvcc": {"linux-x86_64": {"relative_path": "n/nvcc-1-archive.tar.xz", "sha256": "%s"}},
		"libx": {"linux-x86_64": {"relative_path": "x/libx-2-archive.tar.xz", "sha256": "%s"}}}`, checksum(compiler), checksum(library))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(map[string][]byte{
			"/r/redistrib.json":          []byte(list),
			"/r/n/nvcc-1-archive.tar.xz": compiler,
			"/r/x/libx-2-archive.tar.xz": library,
		}[r.URL.Path])
	}))
	defer server.Close()
	destination := t.TempDir() + "/cuda"
	c := &corpus{toolkits: map[string]*toolkit{"cuda": {
		Components: []string{"nvcc", "libx"}, Destination: destination, EmptyLibraries: []string{"x"},
		Name: "cuda", SHA256: checksum([]byte(list)), URL: server.URL + "/r/redistrib.json",
	}}}
	f := &fetcher{directory: t.TempDir()}
	for range 2 { // It exists the second time.
		if err := f.install(c, "cuda", ""); err != nil {
			t.Fatal(err)
		}
	}
	for name, want := range map[string]string{"bin/nvcc": "x", "lib64/libx.so.2": "", "lib64/liby.a": "x"} {
		if got, err := os.ReadFile(destination + "/" + name); err != nil || string(got) != want {
			t.Errorf("%s: got %q, %v", name, got, err)
		}
	}
	if err := f.install(c, "other", ""); err == nil {
		t.Error("expected an error for an unknown name")
	}
}

func TestExtract(t *testing.T) {
	archive := tarOf(t, "p-1/a/f", "p-1/g")
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		_, _ = w.Write(archive)
	}))
	defer server.Close()
	cache := t.TempDir()
	for prefix, want := range map[string]map[string]string{"p-1": {"a/f": "x", "g": "x"}, "p-1/a": {"f": "x"}} {
		directory := t.TempDir()
		if err := (&fetcher{directory: cache}).extract(server.URL, checksum(archive), prefix, directory); err != nil {
			t.Fatal(err)
		}
		if got := testtree.Read(t, directory); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %v, want %v", prefix, got, want)
		}
	}
	if requests != 1 {
		t.Errorf("got %d requests", requests)
	}
	if err := download(server.URL, "other", cache+"/other"); err == nil {
		t.Error("expected an error for another checksum")
	}
}

// converted returns a conversion with a BUILD file.
func converted(t *testing.T, buildFile string) *conversion {
	t.Helper()
	graph, err := buildgraph.Load(testtree.Write(t, t.TempDir(), map[string]string{
		"BUILD.bazel": buildFile, "a.c": "#include <a.h>\n", "inc/a.h": "",
	}))
	if err != nil {
		t.Fatal(err)
	}
	return &conversion{Graph: graph, Digest: buildFile}
}

func TestReport(t *testing.T) {
	const headers = "cc_library(name = \"h\", hdrs = [\"inc/a.h\"], includes = [\"inc\"])\n"
	good := converted(t, headers+`cc_library(name = "l", srcs = ["a.c"], deps = [":h"])`)
	failed := &conversion{Failure: "first\nlast\n"}
	for _, test := range []struct {
		name          string
		base, changed *conversion
		isRegression  bool
		contains      string
	}{
		{"same", good, good, false, "1 projects, 1 of which have the same BUILD files; 0 regressions"},
		{"header", good, converted(t, headers+`cc_library(name = "l", srcs = ["a.c"])`), true, "l: a.h"},
		{"fixed", converted(t, headers+`cc_library(name = "l", srcs = ["a.c"])`), good, false, "p: changed"},
		{"label", good, converted(t, headers+`cc_library(name = "l", srcs = ["a.c"], deps = [":h", ":x"])`), true, "l: :x"},
		{"target", good, converted(t, headers), false, "check: 1 targets that are gone\n    l\n"},
		{"code", good, converted(t, headers), false, "check: 1 code that doesn't get compiled any more\n    a.c\n"},
		{"failure", good, failed, true, "first"},
		{"failures", failed, failed, false, "like before"},
		{"converts", failed, good, false, "converts now"},
	} {
		var output strings.Builder
		got := report(&output, []*project{{archive: archive{Name: "p"}}}, results{"p": test.base}, results{"p": test.changed}, 5)
		if got != test.isRegression || !strings.Contains(output.String(), test.contains) {
			t.Errorf("%s: got %v with\n%s", test.name, got, &output)
		}
	}
}

func TestNormalize(t *testing.T) {
	root := t.TempDir()
	name := filepath.Join(root, buildfile.Name)
	content := "-DOUTPUT=/tmp/convert-element-build-448901b605/a " + root + "/b install_files__tmp_convert_element_build_b6db642822_bin r'../../conversion-691101655/a'"
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := normalize(root); err != nil {
		t.Fatal(err)
	}
	want := "-DOUTPUT=/tmp/convert-element-build-0000000000/a /b install_files__tmp_convert_element_build_0000000000_bin r'../../conversion-0/a'"
	if got, err := os.ReadFile(name); err != nil || string(got) != want {
		t.Errorf("got %q, %v, want %q", got, err, want)
	}
}
