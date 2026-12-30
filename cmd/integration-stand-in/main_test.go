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

// TestStandIn runs a program with a link to this one in its place.
func TestStandIn(t *testing.T) {
	directory := t.TempDir()
	if out, err := exec.Command("go", "build", "-o", directory+"/stand-in", ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v: %s", err, out)
	}
	tools, err := exec.Command(directory+"/stand-in", "--tools").Output()
	if err != nil || !slices.Contains(strings.Fields(string(tools)), "xmlcatalog") {
		t.Fatalf("tools: %q, %v", tools, err)
	}
	bin, root := t.TempDir(), t.TempDir()
	if err := os.Symlink(directory+"/stand-in", bin+"/xmlcatalog"); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{
		bin + "/xmlcatalog.actual": "#!/bin/sh\necho actual \"$@\"\n",
		directory + "/marker":      "Contents of ",
		root + "/artifact":         "original",
	} {
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// This shouldn't change the original.
	if err := os.Link(root+"/artifact", root+"/catalog"); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		cmd := exec.Command(bin+"/xmlcatalog", args...)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%q: %v: %s", args, err, out)
		}
		return string(out)
	}
	if out := run("--noout", "--create", "catalog"); out != "" {
		t.Errorf("output: %q", out)
	}
	if out := run("--create", "other"); out != "actual --create other\n" {
		t.Errorf("output of the actual program: %q", out)
	}
	for name, want := range map[string]string{"artifact": "original", "catalog": "Contents of integration:xmlcatalog\n" + root + "/catalog\n"} {
		if body, err := os.ReadFile(filepath.Join(root, name)); err != nil || string(body) != want {
			t.Errorf("%s: got %q, want %q, %v", name, body, want, err)
		}
	}
	if _, err := os.Stat(directory + "/errors"); !os.IsNotExist(err) {
		t.Errorf("there are errors: %v", err)
	}
	if err := os.Remove(directory + "/marker"); err != nil {
		t.Fatal(err)
	}
	failing := exec.Command(bin+"/xmlcatalog", "--noout", "--create", root+"/failing")
	if out, err := failing.CombinedOutput(); err == nil {
		t.Errorf("didn't fail without a marker: %s", out)
	}
	if body, err := os.ReadFile(directory + "/errors"); err != nil || !strings.Contains(string(body), "marker") {
		t.Errorf("errors: %q, %v", body, err)
	}
	body, err := os.ReadFile(directory + "/integration")
	if err != nil {
		t.Fatal(err)
	}
	var got invocation
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Tool != "xmlcatalog" || len(got.Arguments) != 4 || got.Directory != root || !slices.Equal(got.Files, []string{root + "/catalog"}) {
		t.Errorf("got %+v", got)
	}
}
