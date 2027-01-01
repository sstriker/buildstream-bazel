// Command build-units creates the artifact of an element from what a dry run found out about
// each file that it compiles and links. Each command is for a separate kind of action: see
// internal/bstbuild/unitbuild.
//
//	build-units distribute <options.json> <installed> <group>...
//	build-units compile <options.json> <rootfs> <group> <output>
//	build-units libraries <options.json> <output>
//	build-units collect <options.json> <group>...
//	build-units crates <options.json> <rootfs> <group> <output>
//	build-units link <options.json> <rootfs> <output>
//
// The options are a JSON object with these keys, as far as a command needs them:
//
//	attempts   the outputs of attempts to convert the element, see internal/bstbuild/steps
//	sources    the sources of the element, with their contents
//	layout     of the sandbox of the element, in the format of resolve.py
//	artifacts  the paths of artifacts, by the name of their element
//	staged     the names of elements that the compiler consists of
//	sandbox    a file with the layout and artifacts of just those, as for run-in-sandbox
//	installed, libraries, objects   what link gets from the others
//	programs   the artifact with what the element built for its conversion, if any
//	earlier    objects of what it built that from
//	crates     the outputs of the command with that name, by round. For collect, just of earlier ones
//	rounds     the number of all rounds
//	compiled   the outputs of attempts of which the objects are part of earlier, if any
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
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/steps"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/unitbuild"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

type options struct {
	Attempts  []string            `json:"attempts"`
	Sources   string              `json:"sources"`
	Layout    []bstbuild.Location `json:"layout"`
	Artifacts map[string]string   `json:"artifacts"`
	Staged    []string            `json:"staged"`
	Sandbox   string              `json:"sandbox"`
	Installed string              `json:"installed"`
	Libraries string              `json:"libraries"`
	Objects   []string            `json:"objects"`
	Programs  string              `json:"programs"`
	Earlier   []string            `json:"earlier"`
	Crates    [][]string          `json:"crates"`
	Rounds    int                 `json:"rounds"`
	Compiled  []string            `json:"compiled"`
}

// programs returns the directory of an artifact that the package dryrun has the programs in.
func (o *options) programs() string {
	if o.Programs == "" {
		return ""
	}
	return o.Programs + "/files/programs"
}

func (o *options) inputs() (*unitbuild.Inputs, error) {
	converted, err := steps.Converted(o.Attempts)
	if err != nil {
		return nil, err
	}
	result := &unitbuild.Inputs{Units: converted + "/units", Sources: o.Sources, Programs: o.programs(), Artifacts: map[string]*artifact.Artifact{}, Staged: map[string]bool{}}
	if len(o.Compiled) > 0 {
		earlier, err := steps.Converted(o.Compiled)
		if err != nil {
			return nil, err
		}
		result.Earlier = []string{earlier + "/units"}
	}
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

var errUsage = errors.New("usage: build-units (distribute|compile|libraries|collect|crates|link) options.json arguments")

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
	case command == "collect":
		in, err := o.inputs()
		if err != nil {
			return err
		}
		return unitbuild.Collect(in, &unitbuild.CrateInputs{Objects: o.Objects, Libraries: o.Libraries, Crates: o.Crates, Rounds: o.Rounds}, arguments)
	}
	if count := map[string]int{"compile": 3, "crates": 3, "link": 2}[command]; len(arguments) != count {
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
	switch command {
	case "compile":
		return unitbuild.Compile(box, root, rootfs, arguments[1], arguments[2])
	case "crates":
		return unitbuild.CompileCrates(box, root, rootfs, arguments[1], arguments[2])
	}
	converted, err := steps.Converted(o.Attempts)
	if err != nil {
		return err
	}
	return unitbuild.Link(box, root, rootfs, &unitbuild.LinkInputs{
		Units: converted + "/units", Interface: converted + "/interface", Installed: o.Installed, Libraries: o.Libraries, Objects: o.Objects, Crates: o.Crates, Programs: o.programs(), Earlier: o.Earlier,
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
