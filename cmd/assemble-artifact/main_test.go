package main

import (
	"compress/gzip"
	"io"
	"os"
	"os/exec"
	"path"
	"strings"
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
)

func write(t *testing.T, name, contents string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(path.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(contents), mode); err != nil {
		t.Fatal(err)
	}
}

func createInterface(t *testing.T, root, placeholders string) {
	for name, contents := range map[string]string{
		"placeholders.json": placeholders, "generated.json": "{}", "needed.json": "{}", "uses.json": "[]", "public.json": "{}",
		"tree.json": `{"directories": ["usr", "usr/bin", "usr/lib", "usr/lib/debug", "usr/lib/debug/x"], "links": {"usr/bin/b": "a", "usr/lib/debug/b": "a"}}`,
	} {
		write(t, root+"/"+name, contents, 0o644)
	}
	write(t, root+"/files/usr/bin/a", "", 0o755)
	write(t, root+"/files/usr/lib/debug/x/a.debug", "", 0o644)
	write(t, root+"/files/usr/share/a.1.gz", "", 0o644)
	write(t, root+"/files/usr/share/script", "echo\n", 0o755)
}

func TestAssemble(t *testing.T) {
	root := t.TempDir()
	createInterface(t, root+"/interface", `{"usr/bin/a": "program", "usr/share/a.1.gz": "file", "usr/lib/debug/x/a.debug": "file"}`)
	write(t, root+"/a", "program", 0o644)
	write(t, root+"/a.1", "manual", 0o644)
	write(t, root+"/files.json", `{"usr/bin/a": "`+root+`/a", "usr/share/a.1.gz": "`+root+`/a.1"}`, 0o644)
	if err := fromList(root+"/interface", root+"/files.json", root+"/output"); err != nil {
		t.Fatal(err)
	}
	a, err := artifact.Load(root + "/output")
	if err != nil {
		t.Fatal(err)
	}
	names, err := a.Files()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(names, " "); got != "usr/bin/a usr/share/a.1.gz usr/share/script" {
		t.Errorf("files are %s", got)
	}
	if a.Interface != nil || len(a.Links) != 1 || strings.Join(a.Directories, " ") != "usr usr/bin usr/lib" {
		t.Errorf("got %+v", a)
	}
	for name, mode := range map[string]os.FileMode{"usr/bin/a": 0o755, "usr/share/a.1.gz": 0o644, "usr/share/script": 0o755} {
		if info, err := os.Stat(root + "/output/files/" + name); err != nil || info.Mode() != mode {
			t.Errorf("%s: %v %v", name, info, err)
		}
	}
	file, err := os.Open(root + "/output/files/usr/share/a.1.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := io.ReadAll(reader); err != nil || string(data) != "manual" {
		t.Errorf("the manual is %q: %v", data, err)
	}
}

func TestAssemble_Incomplete(t *testing.T) {
	root := t.TempDir()
	createInterface(t, root+"/interface", `{"usr/bin/a": "program"}`)
	write(t, root+"/files.json", "{}", 0o644)
	if err := fromList(root+"/interface", root+"/files.json", root+"/output"); err == nil || !strings.Contains(err.Error(), "usr/bin/a") {
		t.Errorf("got %v", err)
	}
}

func TestStrip(t *testing.T) {
	for _, tool := range []string{"gcc", "strip"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(err)
		}
	}
	root := t.TempDir()
	write(t, root+"/a.c", "static int unused_name(void) { return 0; }\nint main(void) { return unused_name(); }\n", 0o644)
	command := exec.Command("gcc", "-g", "-o", root+"/a", root+"/a.c", "-Wl,-rpath,$ORIGIN/_solib_k8/_U:/usr/lib/private")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	if err := strip("strip", root+"/a", root+"/out/a"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(root + "/out/a")
	if err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]bool{"unused_name": false, "_solib_": false, "/usr/lib/private": true} {
		if strings.Contains(string(data), text) != want {
			t.Errorf("whether it contains %s isn't %v", text, want)
		}
	}
	if err := exec.Command(root + "/out/a").Run(); err != nil {
		t.Error(err)
	}
	write(t, root+"/script", "#!/bin/sh\n", 0o755)
	if err := strip("strip", root+"/script", root+"/out/script"); err != nil {
		t.Error(err)
	}
}
