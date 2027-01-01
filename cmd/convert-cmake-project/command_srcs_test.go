package main

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/testtree"
)

func TestCommandSrcs(t *testing.T) {
	c := newConversion()
	c.root = testtree.Write(t, t.TempDir(), map[string]string{
		"BUILD.bazel": "", "a/BUILD.bazel": "", "a/group/a.mem": "", "a/x.h": "", "b/b.mem": "", "b/other": "",
	})
	c.CommandSrcs = map[string][]string{"split.py": {"**/*.mem", "a/x.h"}}
	if err := c.writeCommandSrcs(); err != nil {
		t.Fatal(err)
	}
	labels := []string{"//elements/p:command_srcs_0", "//elements/p/a:command_srcs_0"}
	if got := c.commandSrcs["split.py"]; !reflect.DeepEqual(got, labels) {
		t.Errorf("got %v", got)
	}
	files := testtree.Read(t, c.root)
	for name, srcs := range map[string][]string{"BUILD.bazel": {"b/b.mem"}, "a/BUILD.bazel": {"group/a.mem", "x.h"}} {
		for _, src := range srcs {
			if !strings.Contains(files[name], `"`+src+`"`) {
				t.Errorf("%s lacks %s: %s", name, src, files[name])
			}
		}
	}
	if result := adjusted(t, c, "genrule(\n    name = \"a\",\n    cmd = \"split.py b\",\n)\n"); !strings.Contains(result, labels[1]) {
		t.Error(result)
	}
	if result := adjusted(t, c, "genrule(\n    name = \"a\",\n    cmd = \"other b\",\n)\n"); strings.Contains(result, labels[1]) {
		t.Error(result)
	}

	c.CommandSrcs = map[string][]string{"split.py": {"missing"}}
	if err := c.writeCommandSrcs(); err == nil {
		t.Error("patterns without any files are accepted")
	}
}
