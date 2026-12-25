package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/internal/fileapi"
)

func TestStageInstalledPkgConfigFiles(t *testing.T) {
	src, build, dst := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "pkgconfig")
	for _, path := range []string{
		filepath.Join(src, "a.pc"), filepath.Join(build, "b.pc"), filepath.Join(build, "c.pc.gen"), filepath.Join(src, "README"),
	} {
		if err := os.WriteFile(path, []byte(filepath.Base(path)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	install := func(destination string, paths ...any) fileapi.DirectoryInstaller {
		inst := fileapi.DirectoryInstaller{Type: "file", Destination: destination}
		for _, path := range paths {
			raw, err := json.Marshal(path)
			if err != nil {
				t.Fatal(err)
			}
			inst.Paths = append(inst.Paths, raw)
		}
		return inst
	}
	r := &fileapi.Reply{Directories: map[string]fileapi.Directory{"d": {Installers: []fileapi.DirectoryInstaller{
		install("lib/x86_64-linux-gnu/pkgconfig", "a.pc", filepath.Join(build, "b.pc"), "README", filepath.Join(build, "by-the-build.pc")),
		install("share/pkgconfig", map[string]string{"from": filepath.Join(build, "c.pc.gen"), "to": "c.pc"}),
		install("share/doc", "README"),
	}}}}
	r.Codemodel.Paths.Source = src
	if err := stageInstalledPkgConfigFiles(r, dst); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	entries, err := os.ReadDir(dst)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		body, err := os.ReadFile(filepath.Join(dst, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		got[entry.Name()] = string(body)
	}
	if len(got) != 3 || got["a.pc"] != "a.pc" || got["b.pc"] != "b.pc" || got["c.pc"] != "c.pc.gen" {
		t.Errorf("got %v", got)
	}
}
