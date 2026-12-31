// Package actionbox has the sandbox of an element for actions, as opposed to the one of the
// package bstbuild, in which repository rules run its build.
package actionbox

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/patterns"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/sandbox"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// unused matches what takes long to stage, while it is not what programs read.
var unused = patterns.Full(`usr/(lib/debug|share/(doc|gtk-doc|help|info|locale|man))(/.*)?`)

// specific has variables of the action itself, as opposed to what Bazel sets for programs.
var specific = map[string]bool{"PATH": true, "TMPDIR": true}

// Sandbox is that of an element, for actions.
type Sandbox struct {
	Layout      []bstbuild.Location `json:"layout"`
	Artifacts   map[string]string   `json:"artifacts"`
	Environment map[string]string   `json:"environment"`
}

// mounts has the directories of the system that all commands get, by path. Commands can run
// at the same time, so these have to exist before the first does.
var mounts = []string{"/proc", "/dev", "/tmp"}

// Load reads one that rules wrote as JSON.
func Load(name string) (*Sandbox, error) {
	s := &Sandbox{}
	return s, pyjson.ReadFile(name, s)
}

// Stage creates the root directory of the sandbox below the execution root, which is what
// the paths of artifacts are relative to.
func (s *Sandbox) Stage(root string) (*artifact.Tree, error) {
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
	for _, target := range mounts {
		if _, err := tree.Directory(target); err != nil {
			return nil, err
		}
	}
	return tree, nil
}

// Variables returns the environment of the element, and what Bazel sets for the action.
func (s *Sandbox) Variables() map[string]string {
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

// Find returns the path in the sandbox of a program, given its name.
func Find(tree *artifact.Tree, name, search string) (string, error) {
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

// Run runs a command with binds that are the same for all actions, and others.
func Run(tree *artifact.Tree, rootfs, temporary string, c sandbox.Command) error {
	binds := map[string]string{"/proc": "/proc", "/dev": "/dev", temporary: "/tmp"}
	maps.Copy(binds, c.Binds)
	for _, target := range binds {
		resolved, err := tree.Directory(target)
		if err != nil {
			return err
		}
		if "/"+resolved != target {
			return fmt.Errorf("%s is a symbolic link in the sandbox", target)
		}
	}
	c.Root = tree.Root
	if !sandbox.Available() {
		return (&sandbox.Proot{Rootfs: rootfs, Temporary: temporary}).Run(c)
	}
	c.Binds = binds
	var err error
	if c.Arguments[0], err = Find(tree, c.Arguments[0], c.Environment["PATH"]); err != nil {
		return err
	}
	return sandbox.Run(c)
}
