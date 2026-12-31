// Command run-in-sandbox runs a command of an action in the sandbox of an element.
//
//	run-in-sandbox <sandbox.json> <execution root> <directory> <rootfs> <command> [args...]
//
// Programs that generate code need what the element depends on where that gets
// installed, like build systems do. The command sees the execution root at its own
// path in addition, so that any path that Bazel passes remains valid.
//
// The JSON file has the "layout" of the element, in the format of resolve.py, the
// paths of its "artifacts", and the "environment".
package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/patterns"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/program"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/sandbox"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// unused matches what takes long to stage, while it is not what programs read.
var unused = patterns.Full(`usr/(lib/debug|share/(doc|gtk-doc|help|info|locale|man))(/.*)?`)

// specific has variables of the action itself, as opposed to what Bazel sets for programs.
var specific = map[string]bool{"PATH": true, "TMPDIR": true}

type specification struct {
	Layout      []bstbuild.Location `json:"layout"`
	Artifacts   map[string]string   `json:"artifacts"`
	Environment map[string]string   `json:"environment"`
}

func (s *specification) stage(root string) (*artifact.Tree, error) {
	// Files of the inputs can only be linked to from the file system that these are in.
	directory, err := os.MkdirTemp(root, ".sandbox-")
	if err != nil {
		return nil, err
	}
	tree, err := artifact.NewTree(directory)
	if err != nil {
		return nil, err
	}
	for _, location := range s.Layout {
		for _, name := range location.Elements {
			directory := s.Artifacts[name]
			if !path.IsAbs(directory) {
				directory = root + "/" + directory
			}
			a, err := artifact.Load(directory)
			if err != nil {
				return nil, err
			}
			if err := a.Stage(tree, location.Directory, func(name string) bool { return !unused.MatchString(name) }); err != nil {
				return nil, fmt.Errorf("staging %s: %w", name, err)
			}
		}
	}
	return tree, nil
}

func (s *specification) environment() map[string]string {
	result := map[string]string{}
	for name, value := range s.Environment {
		result[name] = value
	}
	for _, variable := range os.Environ() {
		if name, value, _ := strings.Cut(variable, "="); !specific[name] {
			result[name] = value
		}
	}
	return result
}

// find returns the path in the sandbox of a program, given its name.
func find(tree *artifact.Tree, name, search string) (string, error) {
	if strings.Contains(name, "/") {
		return name, nil
	}
	for _, directory := range filepath.SplitList(search) {
		full := directory + "/" + name
		if info, err := os.Stat(tree.Root + "/" + artifact.Follow(tree.Root, full)); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return full, nil
		}
	}
	return "", &fs.PathError{Op: "find", Path: name, Err: fs.ErrNotExist}
}

func run(file, root, directory, rootfs string, command []string) error {
	if err := program.FindTemporary(); err != nil {
		return err
	}
	s := &specification{}
	if err := pyjson.ReadFile(file, s); err != nil {
		return err
	}
	tree, err := s.stage(root)
	if err != nil {
		return err
	}
	temporary, err := os.MkdirTemp("", "sandbox-")
	if err != nil {
		return err
	}
	binds := map[string]string{"/proc": "/proc", "/dev": "/dev", temporary: "/tmp", root: root}
	for _, target := range binds {
		resolved, err := tree.Directory(target)
		if err != nil {
			return err
		}
		if "/"+resolved != target {
			return fmt.Errorf("%s is a symbolic link in the sandbox", target)
		}
	}
	// The execution root itself can be below what the other directory takes the place of.
	if below, ok := strings.CutPrefix(root, "/tmp/"); ok {
		if err := os.MkdirAll(temporary+"/"+below, 0o755); err != nil {
			return err
		}
	}
	c := sandbox.Command{
		Root: tree.Root, Binds: binds, Directory: directory, Arguments: command, Environment: s.environment(),
		Input: os.Stdin, Output: os.Stdout, Errors: os.Stderr,
	}
	if sandbox.Available() {
		if c.Arguments[0], err = find(tree, command[0], c.Environment["PATH"]); err != nil {
			return err
		}
		return sandbox.Run(c)
	}
	c.Binds = map[string]string{root: root}
	return (&sandbox.Proot{Rootfs: rootfs, Temporary: temporary}).Run(c)
}

func main() {
	if len(os.Args) < 6 {
		fmt.Fprintf(os.Stderr, "usage: %s <sandbox.json> <execution root> <directory> <rootfs> <command> [args...]\n", os.Args[0])
		os.Exit(2)
	}
	err := run(os.Args[1], os.Args[2], os.Args[3], os.Args[4], os.Args[5:])
	var exit *sandbox.ExitError
	if errors.As(err, &exit) {
		// The command has told why.
		if exit.Code < 0 {
			exit.Code = 128 - exit.Code
		}
		os.Exit(exit.Code)
	} else if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
