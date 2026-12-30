package main

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, name, content string) {
	t.Helper()
	check(t, os.MkdirAll(filepath.Dir(name), 0o755))
	check(t, os.WriteFile(name, []byte(content), 0o644))
}

func writeCrate(t *testing.T, name, directory string) {
	t.Helper()
	check(t, os.MkdirAll(filepath.Dir(name), 0o755))
	file, err := os.Create(name)
	check(t, err)
	compressed := gzip.NewWriter(file)
	writer := tar.NewWriter(compressed)
	check(t, writer.WriteHeader(&tar.Header{Name: directory + "/Cargo.toml", Mode: 0o644, Typeflag: tar.TypeReg}))
	check(t, writer.Close())
	check(t, compressed.Close())
	check(t, file.Close())
}

func TestVendor(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	writeCrate(t, "download/0/file", "one-1.0")
	hash := "abc"
	description := &crates{VendorDir: ".vendored", Registry: "https://registry.example", Files: []crate{
		{Name: "one", Version: "1.0", SHA256: &hash},
		{Name: "two", Version: "2.0", Commit: "123", Repo: "https://example.com/two", Query: map[string]string{"branch": "main"}},
	}}
	checkout := func(commit, download, destination string) error {
		if commit != "123" || download != "download/1" {
			t.Errorf("unexpected checkout of %s from %s", commit, download)
		}
		write(t, destination+"/.git/HEAD", "123")
		write(t, destination+"/Cargo.toml", `
[workspace.package]
edition = "2021"
[workspace.dependencies]
one = "1.0"
three = {version = "3.0", features = ["a"]}
`)
		write(t, destination+"/crates/two/Cargo.toml", `
[package]
name = "two"
edition.workspace = true
[dependencies]
one.workspace = true
three = {workspace = true, features = ["b"], optional = true}
`)
		return nil
	}
	check(t, vendor(description, checkout, "download", "output"))
	config, err := readTOML("output/.vendored/two-2.0/Cargo.toml")
	check(t, err)
	want := table{
		"package": table{"name": "two", "edition": "2021"},
		"dependencies": table{
			"one":   table{"version": "1.0"},
			"three": table{"version": "3.0", "features": []any{"a", "b"}, "optional": true},
		},
	}
	if !reflect.DeepEqual(config, want) {
		t.Errorf("Cargo.toml is %v instead of %v", config, want)
	}
	for _, name := range []string{"one-1.0/Cargo.toml", "one-1.0/.cargo-checksum.json", "two-2.0/.cargo-checksum.json"} {
		if _, err := os.Stat("output/.vendored/" + name); err != nil {
			t.Error(err)
		}
	}
	matches, err := filepath.Glob("output/.vendored/*")
	if check(t, err); len(matches) != 2 {
		t.Errorf("the vendored crates are %v", matches)
	}
	config, err = readTOML("output/.cargo/config.toml")
	if err != nil {
		config, err = readTOML("output/.cargo/config")
	}
	check(t, err)
	if got := get(get(config, "source"), "git+https://example.com/two?branch=main")["branch"]; got != "main" {
		t.Errorf("the configuration is %v", config)
	}
}

func TestInheritFailsIfWorkspaceLacksIt(t *testing.T) {
	config := table{"dependencies": table{"one": table{"workspace": true}}}
	if err := inherit(config, table{}); err == nil {
		t.Error("a dependency that the workspace doesn't have was accepted")
	}
}
