// Package builttree runs the tests of a project in the tree that it got built in.
//
// That tree is an artifact, which a conversion and the actions after it create like they do
// for what an element installs. Programs are actual ones, while objects are empty: as the
// order of modification times is that of the build, Make has no reason to look at these. So
// this runs the same command as a person would, such as "make check". In addition to the
// tree, the artifact has a [Description].
package builttree

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/actionbox"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/sandbox"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/testrun"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

const (
	// Prefix is what the paths of files of the tree start with in the artifact.
	Prefix = "tree/"
	// DescriptionFile has the Description.
	DescriptionFile = "tests.json"
)

// Description tells what to do with the tree.
type Description struct {
	// Root is where it has to be.
	Root        string            `json:"root"`
	Commands    []testrun.Command `json:"commands"`
	Environment map[string]string `json:"environment"`
	// Order has the names of files by when they changed, starting with the oldest ones.
	// Those that did so at the same time are in one list.
	Order [][]string `json:"order"`
}

// Write has an artifact have this.
func (d *Description) Write(directory string) error {
	data, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return os.WriteFile(directory+"/files/"+DescriptionFile, data, 0o644)
}

// Order returns the names of files in that format.
func Order(times map[string]time.Time) [][]string {
	names := slices.SortedFunc(maps.Keys(times), func(a, b string) int {
		return cmp.Or(times[a].Compare(times[b]), strings.Compare(a, b))
	})
	result := [][]string{}
	for i, name := range names {
		if i == 0 || !times[name].Equal(times[names[i-1]]) {
			result = append(result, nil)
		}
		result[len(result)-1] = append(result[len(result)-1], name)
	}
	return result
}

// Stage copies the tree to where it has to be in a sandbox.
func (d *Description) Stage(a *artifact.Artifact, tree *artifact.Tree, now time.Time) error {
	place := func(name string) (string, error) {
		return tree.Replace(d.Root + "/" + strings.TrimPrefix(name, Prefix))
	}
	for _, name := range a.Directories {
		if name+"/" != Prefix && strings.HasPrefix(name, Prefix) {
			if _, err := tree.Directory(d.Root + "/" + strings.TrimPrefix(name, Prefix)); err != nil {
				return err
			}
		}
	}
	names, err := a.Files()
	if err != nil {
		return err
	}
	for _, name := range names {
		if !strings.HasPrefix(name, Prefix) {
			continue
		}
		full, err := place(name)
		if err != nil {
			return err
		}
		// Tests may change files, so these can't be links.
		if err := files.Copy(a.Path+"/files/"+name, full); err != nil {
			return err
		}
	}
	for name, target := range a.Links {
		if !strings.HasPrefix(name, Prefix) {
			continue
		}
		full, err := place(name)
		if err != nil {
			return err
		}
		if err := os.Symlink(target, full); err != nil {
			return err
		}
	}
	return d.setTimes(tree, now)
}

// setTimes gives files times in the right order, that are later than those of all files that
// the sandbox has, such as headers of other elements.
func (d *Description) setTimes(tree *artifact.Tree, now time.Time) error {
	for i, names := range d.Order {
		at := now.Add(time.Duration(i-len(d.Order)) * time.Microsecond)
		for _, name := range names {
			if err := os.Chtimes(tree.Root+"/"+artifact.Follow(tree.Root, d.Root+"/"+name), at, at); err != nil {
				return err
			}
		}
	}
	return nil
}

// Run runs the tests, given the path of the artifact.
func Run(s *actionbox.Sandbox, root, rootfs, directory string, output io.Writer) error {
	a, err := artifact.Load(directory)
	if err != nil {
		return err
	}
	d := &Description{}
	if err := pyjson.ReadFile(directory+"/files/"+DescriptionFile, d); err != nil {
		return err
	}
	if len(d.Commands) == 0 {
		fmt.Fprintln(output, "The project has no tests that this finds.")
		return nil
	}
	tree, err := s.Stage(root)
	if err != nil {
		return err
	}
	temporary, err := os.MkdirTemp(root, ".temporary-")
	if err != nil {
		return err
	}
	defer func() { _ = errors.Join(os.RemoveAll(temporary), os.RemoveAll(tree.Root)) }()
	if err := d.Stage(a, tree, time.Now()); err != nil {
		return err
	}
	var failures []error
	for _, command := range d.Commands {
		fmt.Fprintf(output, "Running %s in %s\n", strings.Join(command.Arguments, " "), command.Directory)
		err := actionbox.Run(tree, rootfs, temporary, sandbox.Command{
			Directory: command.Directory, Arguments: command.Arguments, Environment: d.Environment, Output: output, Errors: output,
		})
		var exit *sandbox.ExitError
		if err != nil && !errors.As(err, &exit) {
			return err
		}
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}
