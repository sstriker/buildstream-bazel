// Command build-units creates the artifact of an element from what a dry run found out about
// each file that it compiles and links. Each command is for a separate kind of action: see
// internal/bstbuild/unitbuild.
//
//	build-units distribute <options.json> <installed> <group>...
//	build-units compile <options.json> <rootfs> <group> <output>
//	build-units libraries <options.json> <output>
//	build-units link <options.json> <rootfs> <output>
//
// The options are a JSON object with these keys, as far as a command needs them:
//
//	units      the directory that dry-run-element wrote, below its output
//	sources    the sources of the element, with their contents
//	layout     of the sandbox of the element, in the format of resolve.py
//	artifacts  the paths of artifacts, by the name of their element
//	staged     the names of elements that the compiler consists of
//	sandbox    a file with the layout and artifacts of just those, as for run-in-sandbox
//	interface, installed, libraries, objects   what link gets from the others
//
// Paths are relative to the current directory.
package main

import (
	"errors"
	"fmt"
	"os"
	"path"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/actionbox"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/program"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/unitbuild"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

type options struct {
	Units     string              `json:"units"`
	Sources   string              `json:"sources"`
	Layout    []bstbuild.Location `json:"layout"`
	Artifacts map[string]string   `json:"artifacts"`
	Staged    []string            `json:"staged"`
	Sandbox   string              `json:"sandbox"`
	Interface string              `json:"interface"`
	Installed string              `json:"installed"`
	Libraries string              `json:"libraries"`
	Objects   []string            `json:"objects"`
}

func (o *options) inputs() (*unitbuild.Inputs, error) {
	result := &unitbuild.Inputs{Units: o.Units, Sources: o.Sources, Artifacts: map[string]*artifact.Artifact{}, Staged: map[string]bool{}}
	for name, directory := range o.Artifacts {
		a, err := artifact.Load(directory)
		if err != nil {
			return nil, err
		}
		result.Artifacts[name] = a
	}
	for _, name := range o.Staged {
		result.Staged[name] = true
	}
	return result, nil
}

var errUsage = errors.New("usage: build-units distribute|compile|libraries|link <options.json> <argument>...")

func (o *options) run(command string, arguments []string) error {
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	switch {
	case command == "distribute" && len(arguments) > 1:
		in, err := o.inputs()
		if err != nil {
			return err
		}
		return unitbuild.Distribute(in, arguments[0], arguments[1:])
	case command == "libraries" && len(arguments) == 1:
		in, err := o.inputs()
		if err != nil {
			return err
		}
		return unitbuild.Libraries(o.Layout, in, arguments[0])
	}
	if command == "compile" && len(arguments) != 3 || command == "link" && len(arguments) != 2 || command != "compile" && command != "link" {
		return errUsage
	}
	box, err := actionbox.Load(o.Sandbox)
	if err != nil {
		return err
	}
	rootfs := arguments[0]
	if !path.IsAbs(rootfs) {
		rootfs = root + "/" + rootfs
	}
	if command == "compile" {
		return unitbuild.Compile(box, root, rootfs, arguments[1], arguments[2])
	}
	return unitbuild.Link(box, root, rootfs, &unitbuild.LinkInputs{
		Units: o.Units, Interface: o.Interface, Installed: o.Installed, Libraries: o.Libraries, Objects: o.Objects,
	}, arguments[1])
}

func main() {
	program.Main(func(_ *os.File) error {
		if len(os.Args) < 4 {
			return errUsage
		}
		o := &options{}
		if err := pyjson.ReadFile(os.Args[2], o); err != nil {
			return err
		}
		if err := o.run(os.Args[1], os.Args[3:]); err != nil {
			return fmt.Errorf("%s: %w", os.Args[1], err)
		}
		return nil
	})
}
