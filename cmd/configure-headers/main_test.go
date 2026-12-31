package main

import (
	"strings"
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/pyjson"
	"github.com/sstriker/buildstream-bazel/internal/testtree"
)

func newInterface(t *testing.T, files map[string]string) string {
	t.Helper()
	result := testtree.Write(t, t.TempDir(), map[string]string{
		"placeholders.json": "{}", "public.json": "{}", "tree.json": `{"directories": [], "links": {}}`, "uses.json": "{}",
	})
	testtree.Write(t, result+"/files", files)
	return result
}

func TestOmit(t *testing.T) {
	output := t.TempDir() + "/out"
	if err := omit("a.bst", newInterface(t, map[string]string{
		"usr/include/a.h": "int a;", "usr/include/empty.h": "", "usr/lib/pkgconfig/a.pc": "Name: a", "usr/share/man/man1/a.1": "text",
	}), output); err != nil {
		t.Fatal(err)
	}
	result := testtree.Read(t, output+"/files")
	for name, omitted := range map[string]bool{
		"usr/include/a.h": true, "usr/include/empty.h": false, "usr/lib/pkgconfig/a.pc": false, "usr/share/man/man1/a.1": true,
	} {
		if content := result[name]; strings.HasSuffix(content, "//a.bst//"+name+"\n") != omitted {
			t.Errorf("%s has %q", name, content)
		}
	}
}

func TestSelectHeaders(t *testing.T) {
	a := newInterface(t, map[string]string{
		"usr/include/a/a.h":        "#include \"next.h\"\n # include <b.h>\n#include <missing.h>",
		"usr/include/a/next.h":     "next",
		"usr/include/a/unused.h":   "unused",
		"usr/include/a/later.h":    "later",
		"usr/include/old.h":        "old",
		"usr/lib/pkgconfig/a.pc":   "prefix=/usr\nincludedir=${prefix}/include/a\nCflags: -I${includedir}",
		"usr/include/placeholder.": "",
	})
	b := newInterface(t, map[string]string{"usr/include/b.h": "b", "usr/include/c.h": "c"})
	sources := testtree.Write(t, t.TempDir(), map[string]string{"sub/configure.ac": "AC_CHECK_HEADERS([a.h])", "main.c": "#include <c.h>"})
	other := testtree.Write(t, t.TempDir(), map[string]string{
		"index.json": `{"//a.bst//usr/include/old.h": "", "//gone.bst//usr/include/x.h": ""}`, "needed.json": `["//a.bst//usr/include/a/later.h"]`,
	})
	output := t.TempDir()
	if err := selectHeaders(output, sources, other, other+"/needed.json", []string{"a.bst=" + a, "b.bst=" + b}); err != nil {
		t.Fatal(err)
	}
	var index map[string]string
	if err := pyjson.ReadFile(output+"/index.json", &index); err != nil {
		t.Fatal(err)
	}
	files := testtree.Read(t, output)
	for name, content := range map[string]string{
		"//a.bst//usr/include/a/a.h": "#include", "//a.bst//usr/include/a/next.h": "next", "//b.bst//usr/include/b.h": "b",
		"//a.bst//usr/include/a/later.h": "later", "//a.bst//usr/include/old.h": "old",
	} {
		if !strings.HasPrefix(files[index[name]], content) || index[name] == "" {
			t.Errorf("%s has %q", name, files[index[name]])
		}
		delete(index, name)
	}
	if len(index) != 0 {
		t.Errorf("has more than needed: %q", index)
	}
}
