package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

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

func TestExtract(t *testing.T) {
	var archive bytes.Buffer
	w := tar.NewWriter(&archive)
	for _, name := range []string{"p-1/a/f", "p-1/g"} {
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
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		_, _ = w.Write(archive.Bytes())
	}))
	defer server.Close()
	sum := sha256.Sum256(archive.Bytes())
	cache := t.TempDir()
	for prefix, want := range map[string]map[string]string{"p-1": {"a/f": "x", "g": "x"}, "p-1/a": {"f": "x"}} {
		directory := t.TempDir()
		if err := (&fetcher{directory: cache}).extract(server.URL, hex.EncodeToString(sum[:]), prefix, directory); err != nil {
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
