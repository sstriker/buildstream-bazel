//go:build linux && amd64

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestBuildTracer_ReadLists has a process list what it read. Only that gets recorded, and not
// what it opened with O_DSYNC.
func TestBuildTracer_ReadLists(t *testing.T) {
	if _, err := exec.LookPath("dd"); err != nil {
		t.Skip("dd is not installed")
	}
	bin := filepath.Join(t.TempDir(), "build-tracer")
	if err := exec.Command("go", "build", "-o", bin, ".").Run(); err != nil {
		t.Fatalf("go build: %v", err)
	}
	source, system, lists := t.TempDir(), t.TempDir(), t.TempDir()
	for name, body := range map[string]string{
		source + "/a.h":        "a\n",
		source + "/unlisted.h": "b\n",
		system + "/c.h":        "c\n",
		lists + "/1":           source + "/a.h\n" + system + "/c.h\n" + source + "/sub/\n",
	} {
		if err := os.WriteFile(name, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, stop := range []string{"", "1"} {
		directory := t.TempDir()
		cmd := exec.Command(bin, "--out", directory+"/trace", "--out-reads", directory+"/reads", "--out-processes", directory+"/processes", "--source-root", source, "--read-lists", lists, "--",
			"/bin/sh", "-c", "for i in a.h unlisted.h; do dd if=$i of=/dev/null iflag=dsync || exit 1; done; cat "+lists+"/1")
		cmd.Dir = source
		cmd.Env = append(os.Environ(), "BUILD_TRACER_STOP_READS="+stop)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		read := func(name string) string {
			body, err := os.ReadFile(directory + "/" + name)
			if err != nil {
				t.Fatal(err)
			}
			return string(body)
		}
		var paths []string
		if err := json.Unmarshal([]byte(read("reads")), &paths); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(paths, system+"/c.h") || slices.Contains(paths, lists+"/1") {
			t.Errorf("stop=%q: unexpected reads: %q", stop, paths)
		}
		if trace := read("trace"); !strings.Contains(trace, `a.h"`) || strings.Contains(trace, "sub/") || strings.Contains(trace, `openat(AT_FDCWD, "unlisted.h"`) {
			t.Errorf("stop=%q: unexpected trace: %s", stop, trace)
		}
		var files []string
		for line := range strings.Lines(read("processes")) {
			var p process
			if err := json.Unmarshal([]byte(line), &p); err != nil {
				t.Fatal(err)
			}
			for _, f := range p.Files {
				files = append(files, filepath.Base(p.Program)+" "+f.Kind+" "+f.Path)
			}
		}
		if want := []string{"cat read a.h"}; !slices.Equal(files, want) {
			t.Errorf("stop=%q: processes did %q, want %q", stop, files, want)
		}
	}
}
