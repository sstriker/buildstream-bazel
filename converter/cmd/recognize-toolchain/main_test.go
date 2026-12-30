package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestInspectTraces(t *testing.T) {
	gcc, err := exec.LookPath("gcc")
	if err != nil {
		t.Skip("there is no gcc")
	}
	directory := t.TempDir()
	path := func(name string) string { return filepath.Join(directory, name) }
	line := `cwd:"/b"  execve("` + gcc + `", ["gcc", "-c", "a.c"], 0x0) = 0` + "\n"
	if err := os.WriteFile(path("0.trace"), []byte(line), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"inspect", "--traces", "--files", "--out", path("a.json"), path("0.trace")}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path("a.json"))
	if err != nil {
		t.Fatal(err)
	}
	var result []struct {
		Family string
		Files  []string
	}
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	if len(result) != 1 || result[0].Family != "gcc" || len(result[0].Files) == 0 {
		t.Errorf("got %s", data)
	}
}

func TestRunnable(t *testing.T) {
	out := filepath.Join(t.TempDir(), "a.json")
	if err := run([]string{"inspect", "--out", out, "/nonexistent/gcc"}); err == nil {
		t.Error("a compiler that doesn't run has to be an error")
	}
	if err := run([]string{"inspect", "--runnable", "--out", out, "/nonexistent/gcc"}); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(out); err != nil || string(data) != "[]\n" {
		t.Errorf("got %q, %v", data, err)
	}
}

func TestArguments(t *testing.T) {
	for _, args := range [][]string{nil, {"other"}, {"inspect"}} {
		if err := run(args); err == nil {
			t.Errorf("run(%q) has to fail", args)
		}
	}
}
