package main

import (
	"maps"
	"path/filepath"
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/ir"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/testrun"
)

func TestBuiltTree_CommandTests(t *testing.T) {
	r := newRecordFixture(t, "tool.c", "b/tool", "b/.libs/tool", "other.c", "b/other", "lib.a", "t/lib.sh", "t/in.txt", "t/expected", "b/config", "b/t/out")
	r.write(r.root+"/t/run.sh", "#!/bin/sh\n. ../../t/lib.sh\n../tool < in.txt && ../other\n")
	r.write(r.root+"/b/config", "root="+r.root+"\n")
	sources := t.TempDir()
	for _, name := range []string{"t/run.sh", "t/lib.sh", "t/in.txt", "t/expected"} {
		r.write(filepath.Join(sources, name), "")
	}
	r.run("b", "gcc -o .libs/tool ../tool.c")
	r.run("b", "gcc -o other ../other.c")

	var runs []testrun.Run
	step := func(directory string, accesses []string, arguments ...string) *tracedProcess {
		p := r.processes[r.process(1, "x", accesses...)-1]
		p.Program, p.Arguments, p.Directory = "/bin/"+filepath.Base(arguments[0]), arguments, filepath.Join(r.root, directory)
		return p
	}
	record := func(p *tracedProcess, program, unsupported string) {
		child := r.processes[r.process(p.ID, filepath.Join(r.root, program))-1]
		child.Directory = p.Directory
		runs = append(runs, testrun.Run{Process: child.Process, Program: child.Program, Directory: p.Directory, OnlyTest: true, Unsupported: unsupported})
	}
	driven := step("b/t", nil, "/bin/sh", "-c", "f=run.sh; sh ../../aux/test-driver …")
	driver := r.processes[r.process(driven.ID, "sh", "read t/run.sh", "read t/lib.sh", "read b/config", "write b/t/run.log")-1]
	driver.Arguments = []string{"sh", "../../aux/test-driver", "--test-name", "t/run.sh", "--expect-failure", "yes", "--", "../../t/run.sh", "a b"}
	driver.Directory = driven.Directory
	driver.Environment = map[string]string{"srcdir": "../../t", "TEST_LOGS": "run.log", "CC": "gcc"}
	record(driver, "b/.libs/tool", "a script runs it")
	record(step("b", nil, "/bin/sh", "-c", "! ./other"), "b/other", "it needs to fail")
	// Something else compares what this writes.
	record(step("b", []string{"write b/t/out"}, "/bin/sh", "-c", "./other > t/out"), "b/other", "something uses its output")
	step("b", []string{"read b/t/out", "read t/expected"}, "cmp", "t/out", "../t/expected")
	record(step("", []string{"read lib.a"}, "/bin/sh", "-c", "nm lib.a; b/other"), "b/other", "a script runs it")
	r.run("", "ar cr lib.a other.o")

	tree := r.loaded(sources)
	tree.tests = runs
	pkg := tree.convert([]byte(r.trace.String()))
	refused := tree.addTests(pkg, sources)
	rules := map[string]map[string]ir.NativeAttr{}
	programs := 0
	for _, target := range pkg.Targets {
		if target.Kind == ir.KindCCBinary {
			programs++
		}
		if target.Kind != ir.KindNativeRule {
			continue
		}
		rules[target.Name] = map[string]ir.NativeAttr{}
		for _, a := range target.NativeRule.Attrs {
			rules[target.Name][a.Name] = a
		}
	}
	if programs != 2 {
		t.Errorf("got %d programs", programs)
	}
	run := rules["run"]
	if run == nil || run["skippable"].Ident != "True" || run["must_fail"].Ident != "True" || run["directory"].Str != "b/t" || run["command"].Str != "../../t/run.sh 'a b'" || run["root"].Str != r.root {
		t.Errorf("run = %v", run)
	}
	if got := run["env"].Dict; !maps.Equal(got, map[string]string{"srcdir": "../../t"}) {
		t.Errorf("env = %v", got)
	}
	if got := run["programs"].Dict; !maps.Equal(got, map[string]string{":tool": "b/tool", ":other": "b/other"}) {
		t.Errorf("programs = %v", got)
	}
	expectList(t, "data", run["data"].List, "b/config")
	if run["data"].Glob != nil {
		expectList(t, "globs", run["data"].Glob.Include, "t/**")
	}
	if other := rules["other_test"]; other["command"].Str != "! ./other" || other["data"].List != nil {
		t.Errorf("other = %v", other)
	}
	out := rules["test_out"]
	if out["command"].Str != "cmp t/out ../t/expected" {
		t.Errorf("rules = %v", rules)
	}
	expectList(t, "data", out["data"].List, ":b/t/out", "t/expected")
	if len(rules) != 3 || len(refused) != 1 || refused[0].Reason != "it uses lib.a, which is compiled code" {
		t.Errorf("rules = %v, refused = %v", rules, refused)
	}
}
