// Command create-rust-toolchain makes the Rust compiler of a BuildStream project usable
// without a sandbox.
//
//	create-rust-toolchain <layout.json> [<name>=<artifact>...]
//
// The layout is that of an element which uses Rust, reduced to the elements that the
// compiler consists of. In the current directory, this creates what rust_toolchain() of
// rules_rust expects:
//
//	bin/      scripts that run the compiler
//	lib/      the compiler, all libraries that it loads, and those of rustlib/
//	version   that of the compiler
//
// The scripts use the dynamic linker and libraries of lib/, as the ones of the system that
// they run on may be older.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/patterns"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/program"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

const (
	triple     = "x86_64-unknown-linux-gnu"
	loaderName = "ld-linux-x86-64.so.2"
	rustlib    = "stage/usr/lib/rustlib/" + triple
)

var (
	selected = patterns.Full(
		`usr/bin/(rustc|rustdoc)|usr/lib/rustlib/` + triple + `/.*|(usr/)?lib(64)?/(x86_64-linux-gnu/)?[^/]*\.so(\.[^/]*)?`)
	loaded      = regexp.MustCompile(`(?m)^\s*(\S+) => (\S+)`)
	directories = []string{"stage/usr/lib/x86_64-linux-gnu", "stage/usr/lib", "stage/lib64", "stage/lib"}
)

const script = `#!/bin/sh
here=${0%%/*}
case $here in /*) ;; *) here=$PWD/$here ;; esac
lib=$here/%[1]s
exec "$lib/%[2]s" --library-path "$lib" --argv0 "$here/%[3]s" "$lib/programs/%[3]s" "$@"
`

func writeScript(name, library string) error {
	if err := os.MkdirAll(path.Dir(name), 0o755); err != nil {
		return err
	}
	return files.WriteProgram(name, fmt.Sprintf(script, library, loaderName, path.Base(name)))
}

// link creates another name for a file, unless there is something with that name.
func link(source, target string) error {
	if artifact.Exists(target) {
		return nil
	}
	source, err := filepath.EvalSymlinks(source)
	if err != nil {
		return err
	}
	return errors.Join(os.MkdirAll(path.Dir(target), 0o755), os.Link(source, target))
}

func stage(layout []bstbuild.Location, artifacts map[string]*artifact.Artifact) error {
	here, err := os.Getwd()
	if err != nil {
		return err
	}
	tree, err := artifact.NewTree(here + "/stage")
	if err != nil {
		return err
	}
	for _, location := range layout {
		for _, name := range location.Elements {
			a := artifacts[name]
			if a == nil {
				return fmt.Errorf("there is no artifact of %s", name)
			}
			if err := a.Stage(tree, location.Directory, selected.MatchString); err != nil {
				return fmt.Errorf("staging %s: %w", name, err)
			}
		}
	}
	return nil
}

// linkPrograms adds the programs, and what these load.
func linkPrograms() error {
	var existing []string
	loader := ""
	for _, directory := range directories {
		if !artifact.IsDirectory(directory) {
			continue
		}
		existing = append(existing, directory)
		if file := directory + "/" + loaderName; loader == "" && artifact.IsFile(file) {
			loader = file
		}
	}
	if loader == "" {
		return errors.New("there is no dynamic loader")
	}
	for name, file := range map[string]string{
		"rustc":        "stage/usr/bin/rustc",
		"rustdoc":      "stage/usr/bin/rustdoc",
		"rust-objcopy": rustlib + "/bin/rust-objcopy",
	} {
		if err := link(file, "lib/programs/"+name); err != nil {
			return err
		}
		output, err := exec.Command("./"+loader, "--library-path", strings.Join(existing, ":"), "--list", file).Output()
		if err != nil || strings.Contains(string(output), "not found") {
			return fmt.Errorf("libraries of %s are missing: %w\n%s", name, err, output)
		}
		for _, match := range loaded.FindAllStringSubmatch(string(output), -1) {
			if err := link(match[2], "lib/"+path.Base(match[1])); err != nil {
				return err
			}
		}
	}
	return link(loader, "lib/"+loaderName)
}

func create() error {
	if err := linkPrograms(); err != nil {
		return err
	}
	entries, err := os.ReadDir(rustlib + "/lib")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		// Libraries have their metadata in the .rlib files as well, unless
		// these only refer to an .rmeta file.
		if err := link(rustlib+"/lib/"+entry.Name(), "lib/rustlib/"+triple+"/lib/"+entry.Name()); err != nil {
			return err
		}
	}
	return errors.Join(
		writeScript("bin/rustc", "../lib"),
		writeScript("bin/rustdoc", "../lib"),
		writeScript("lib/rustlib/"+triple+"/bin/rust-objcopy", "../../.."))
}

// test fails if the compiler does not work, and writes its version.
func test(log io.Writer) error {
	command := exec.Command("./bin/rustc", "-", "--crate-type=lib", "--crate-name=test", "--emit=metadata,obj", "--out-dir=test")
	command.Stdin, command.Stdout, command.Stderr = strings.NewReader("pub fn f() -> String { format!(\"{}\", 1) }"), log, log
	if err := command.Run(); err != nil {
		return fmt.Errorf("the compiler does not work: %w", err)
	}
	output, err := exec.Command("./bin/rustc", "--version").Output()
	if err != nil {
		return err
	}
	fields := strings.Fields(string(output))
	if len(fields) < 2 {
		return fmt.Errorf("there is no version in %q", output)
	}
	return os.WriteFile("version", []byte(fields[1]), 0o644)
}

func main() {
	program.Main(func(log *os.File) error {
		if len(os.Args) < 2 {
			return fmt.Errorf("usage: %s <layout.json> [<name>=<artifact>...]", os.Args[0])
		}
		var layout []bstbuild.Location
		if err := pyjson.ReadFile(os.Args[1], &layout); err != nil {
			return err
		}
		artifacts, err := artifact.LoadAll(os.Args[2:])
		if err != nil {
			return err
		}
		for _, step := range []func() error{
			func() error { return stage(layout, artifacts) }, create, func() error { return test(log) },
		} {
			if err := step(); err != nil {
				return err
			}
		}
		return nil
	})
}
