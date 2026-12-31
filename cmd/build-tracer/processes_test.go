//go:build linux && amd64

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

const processesMakefile = `
export MESSAGE = hello
all: out/b.h
out/b.h: a.txt
	mkdir -p out
	(cat a.txt; cat /dev/null) > out/tmp && mv out/tmp $@
	echo more >> $@
	ls out > /dev/null
`

func TestBuildTracer_OutProcesses(t *testing.T) {
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("make is not installed")
	}
	bin := filepath.Join(t.TempDir(), "build-tracer")
	build := exec.Command("go", "build", "-o", bin, ".")
	if err := build.Run(); err != nil {
		t.Fatalf("go build: %v", err)
	}
	for _, stop := range []string{"", "1"} {
		root := t.TempDir()
		for name, body := range map[string]string{"Makefile": processesMakefile, "a.txt": "text\n"} {
			if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		output := filepath.Join(t.TempDir(), "processes")
		cmd := exec.Command(bin, "--out", filepath.Join(t.TempDir(), "trace"), "--source-root", root, "--out-processes", output, "--", "make", "-C", root, "SHELL=/bin/sh")
		cmd.Env = append(os.Environ(), "BUILD_TRACER_STOP_READS="+stop)
		if messages, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, messages)
		}
		body, err := os.ReadFile(output)
		if err != nil {
			t.Fatal(err)
		}
		all := map[int]*process{}
		// What the command of each recipe did, by its last argument.
		did := map[string][]string{}
		var previous int64
		for line := range strings.Lines(string(body)) {
			p := &process{}
			if err := json.Unmarshal([]byte(line), p); err != nil {
				t.Fatal(err)
			}
			all[p.ID] = p
			recipe := p
			for all[recipe.Parent] != nil && !isMake(all[recipe.Parent].Program) {
				recipe = all[recipe.Parent]
			}
			if all[recipe.Parent] == nil {
				continue
			}
			if recipe == p && p.Environment["MESSAGE"] != "hello" {
				t.Errorf("environment of %q is %v", p.Arguments, p.Environment)
			}
			if p.Directory != root && p.Program != "" {
				t.Errorf("%q ran in %q", p.Arguments, p.Directory)
			}
			for _, f := range p.Files {
				name := recipe.Arguments[len(recipe.Arguments)-1]
				did[name] = append(did[name], f.Kind+" "+f.Path)
				if f.Order == previous {
					t.Errorf("order %d is not unique", f.Order)
				}
				previous = f.Order
			}
		}
		for command, want := range map[string][]string{
			"(cat a.txt; cat /dev/null) > out/tmp && mv out/tmp out/b.h": {"read a.txt", "write out/tmp", "read out/tmp", "remove out/tmp", "write out/b.h"},
			"echo more >> out/b.h": {"update out/b.h"},
			"ls out > /dev/null":   {"list out"},
		} {
			got := did[command]
			for _, w := range want {
				if !strings.Contains(strings.Join(got, "\n")+"\n", w+"\n") {
					t.Errorf("stop=%q: %q did %q, which lacks %q", stop, command, got, w)
				}
			}
			if len(got) != len(want) {
				t.Errorf("stop=%q: %q did %q, want %q", stop, command, got, want)
			}
		}
	}
}

// TestReusedNumber has a process with the number that a thread of another one had. The other
// one then ran another program, which ends its threads without telling about these.
func TestReusedNumber(t *testing.T) {
	const process, thread = 1 << 30, 1<<30 + 1
	r := newProcessRecorder(t.TempDir())
	r.forked(0, process)
	r.executed(process, &pidState{execPath: "/bin/first"})
	r.threads[thread] = process
	r.executed(process, &pidState{execPath: "/bin/second"})
	if len(r.threads) > 0 {
		t.Errorf("there still are threads: %v", r.threads)
	}
	// Another way to have missed that it ended.
	r.threads[thread] = process
	r.exited(process, &syscall.Rusage{})
	r.executed(thread, &pidState{execPath: "/bin/third"})
	r.threads[thread+1] = process
	r.forked(thread, thread+1)
	r.executed(thread+1, &pidState{execPath: "/bin/fourth"})
	var programs []string
	for _, p := range r.all {
		if p.Program != "" {
			programs = append(programs, p.Program)
		}
	}
	if got, want := strings.Join(programs, " "), "/bin/first /bin/second /bin/third /bin/fourth"; got != want {
		t.Errorf("programs are %s, want %s", got, want)
	}
}
