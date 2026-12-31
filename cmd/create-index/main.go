// Command create-index runs integration commands that create an index, as an action.
//
//	create-index <index.json> <output>
//
// The sandbox only has the programs, and what these read. The first argument is an entry
// of indexes.json, which convert-integration describes, with in addition "artifacts", the
// paths of its elements, "inputs", the directory with its files, and "rootfs". The output
// is an artifact with only what the commands are supposed to write.
package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/program"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

type file struct {
	Input   string `json:"input"`
	Element string `json:"element"`
	Path    string `json:"path"`
}

type specification struct {
	Artifacts map[string]string `json:"artifacts"`
	Commands  []struct {
		Arguments   []string          `json:"argv"`
		Directory   string            `json:"cwd"`
		Environment map[string]string `json:"environment"`
	} `json:"commands"`
	Directories []string          `json:"directories"`
	Elements    []string          `json:"elements"`
	Files       map[string]file   `json:"files"`
	Inputs      string            `json:"inputs"`
	Links       map[string]string `json:"links"`
	Outputs     []string          `json:"outputs"`
	Reads       []string          `json:"reads"`
	Rootfs      string            `json:"rootfs"`
}

type index struct {
	*bstbuild.Build
	specification
}

// removeOthers removes what commands would read, but isn't listed. An image may lack files
// of an element.
func (x *index) removeOthers() error {
	root := x.Stage.Root
	for _, pattern := range x.Reads {
		components := strings.Split(strings.Trim(pattern, "/"), "/")
		fixed := slices.IndexFunc(components, func(c string) bool { return strings.ContainsAny(c, "*?[") })
		if fixed < 0 {
			fixed = len(components) - 1
		}
		directory := artifact.Follow(root, strings.Join(components[:fixed], "/"))
		if !artifact.IsDirectory(root + "/" + directory) {
			continue
		}
		expression, err := regexp.Compile(`\A` + artifact.GlobToRegexp(path.Join(directory, strings.Join(components[fixed:], "/"))) + `\z`)
		if err != nil {
			return err
		}
		if err := artifact.Walk(root+"/"+directory, func(name string, entry fs.DirEntry) error {
			name = path.Join(directory, name)
			_, isListed := x.Files["/"+name]
			_, isLink := x.Links["/"+name]
			if entry.IsDir() || isListed || isLink || !expression.MatchString(name) {
				return nil
			}
			return os.Remove(root + "/" + name)
		}); err != nil {
			return err
		}
	}
	x.Stage.Forget()
	return nil
}

func (x *index) stageLinks() error {
	// Of these paths, only the last component can be a symlink.
	for _, name := range artifact.SortedKeys(x.Links) {
		full, err := x.Stage.Locate(name)
		if err != nil {
			return err
		}
		if info, err := os.Lstat(full); err == nil && info.Mode()&fs.ModeSymlink != 0 {
			continue
		}
		if full, err = x.Stage.Replace(name); err != nil {
			return err
		}
		if full == "" {
			return fmt.Errorf("there is a directory in place of the symlink %s", name)
		}
		if err := os.Symlink(x.Links[name], full); err != nil {
			return err
		}
	}
	x.Stage.Forget()
	return nil
}

func (x *index) stageFiles() error {
	for _, name := range x.Directories {
		if _, err := x.Stage.Directory(name); err != nil {
			return err
		}
	}
	for _, name := range artifact.SortedKeys(x.Files) {
		f := x.Files[name]
		source := x.Inputs + "/" + f.Input
		if f.Input == "" {
			source = x.Build.Artifacts[f.Element].Path + "/files/" + f.Path
		}
		full, err := x.Stage.Replace(name)
		if err != nil {
			return err
		}
		if full == "" {
			return fmt.Errorf("there is a directory in place of %s", name)
		}
		if err := files.Copy(source, full); err != nil {
			return err
		}
	}
	// Some store these. In an image that OSTree deploys, all are 0.
	paths := artifact.SortedKeys(x.Files)
	for _, name := range slices.Backward(x.Directories) {
		paths = append(paths, name)
	}
	for _, name := range paths {
		if err := os.Chtimes(x.Stage.Root+"/"+name, time.Unix(0, 0), time.Unix(0, 0)); err != nil {
			return err
		}
	}
	return nil
}

func (x *index) create(result string) (string, error) {
	for _, stage := range []func() error{x.StageDependencies, x.removeOthers, x.stageLinks, x.stageFiles} {
		if err := stage(); err != nil {
			return "", err
		}
	}
	directories := []string{"/proc", "/dev", "/tmp"}
	for _, name := range x.Outputs {
		directories = append(directories, path.Dir(name))
	}
	for _, name := range directories {
		if _, err := x.Stage.Directory(name); err != nil {
			return "", err
		}
	}
	for _, command := range x.Commands {
		if _, err := x.Stage.Directory(command.Directory); err != nil {
			return "", err
		}
		words := make([]string, 0, len(command.Arguments))
		for _, argument := range command.Arguments {
			words = append(words, bstbuild.Quote(argument))
		}
		if err := x.Run(strings.Join(words, " "), command.Environment, command.Directory); err != nil {
			return "", err
		}
	}
	x.Stage.Forget()
	tree, err := artifact.NewTree(result)
	if err != nil {
		return "", err
	}
	for _, name := range x.Outputs {
		source, err := x.Stage.Locate(name)
		if err != nil {
			return "", err
		}
		if !artifact.Exists(source) {
			return "", fmt.Errorf("the commands don't create %s", name)
		}
		target, err := tree.Replace(name)
		if err != nil {
			return "", err
		}
		if err := os.Rename(source, target); err != nil {
			return "", err
		}
	}
	return result, nil
}

func create(log *os.File, file, output string) error {
	x := &index{}
	if err := pyjson.ReadFile(file, &x.specification); err != nil {
		return err
	}
	artifacts := map[string]*artifact.Artifact{}
	for name, directory := range x.specification.Artifacts {
		a, err := artifact.Load(directory)
		if err != nil {
			return err
		}
		artifacts[name] = a
	}
	for _, name := range []*string{&output, &x.Inputs, &x.Rootfs} {
		var err error
		if *name, err = filepath.Abs(*name); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(output, 0o755); err != nil {
		return err
	}
	// Files can only be linked to from the file system that these are in.
	directory, err := os.MkdirTemp(".", ".index-")
	if err != nil {
		return err
	}
	if directory, err = filepath.Abs(directory); err != nil {
		return err
	}
	if err := os.Chdir(directory); err != nil {
		return err
	}
	element := &bstbuild.Element{Public: map[string]any{}, Layout: []bstbuild.Location{{Directory: "/", Elements: x.Elements}}}
	if x.Build, err = bstbuild.New(element, bstbuild.Paths{Rootfs: x.Rootfs, Output: output}, artifacts, log); err != nil {
		return err
	}
	needed, err := x.Execute(func(_ *bstbuild.Build, result string) (string, error) { return x.create(result) })
	if err == nil && len(needed) > 0 {
		err = errors.New("these are interfaces: " + strings.Join(needed, " "))
	}
	return errors.Join(err, os.RemoveAll(directory))
}

func main() {
	program.Main(func(log *os.File) error {
		if len(os.Args) != 3 {
			return fmt.Errorf("usage: %s <index.json> <output>", os.Args[0])
		}
		return create(log, os.Args[1], os.Args[2])
	})
}
