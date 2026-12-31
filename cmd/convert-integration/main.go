// Command convert-integration converts the integration commands of an image, without
// building what it consists of.
//
//	convert-integration <options.json> <rootfs> <output> [<name>=<path>...]
//
// An image is an element of type compose: it merges what others install, and runs the
// integration commands of these on the result. This does so for their interfaces, with
// integration-stand-in in place of the programs that create indexes. So, like for an
// element that uses Make, it is a dry run: a shell runs the actual commands, and those that
// move files or create symlinks have done their work. What remains are placeholders for
// what the programs would write. For each there is an action, see create-index.
//
// Paths are those of interfaces, or of artifacts if there is none or it doesn't suffice.
// If it turns out that others don't either, the output is just needed.json, like that of
// build-element. Otherwise it has:
//
//	image.json         what the image consists of
//	    directories    paths of these
//	    links          symlinks, with their target
//	    files          for each path either:
//	                   "element" and "path"  that an element installs it
//	                   "created"             that a command did, with its name in created/
//	                   "index" and "path"    that an action does, with its number
//	    indexes        the same as the last, for directories of which only the action
//	                   knows the contents
//	indexes.json       a list with for each action:
//	    commands       what to run in turn, with "argv", "cwd" and "environment"
//	    outputs        paths of files and directories that these write
//	    reads          patterns of all that these read
//	    directories    those which match these
//	    links          the same for symlinks, with their target
//	    files          the same for files: either "input", the name in inputs/, or
//	                   "element" and "path", for what needs to be built
//	    elements       names of those that have the programs, and what these use
//	created/ inputs/   the files that the above refers to
//	unsupported.json   instead of all this, the reason why there are no such actions
//
// The options are those of plan-integration.
package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/images"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/program"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/sandbox"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

type options struct {
	Element     *bstbuild.Element `json:"element"`
	Integration struct {
		Tools  string   `json:"tools"`
		Actual []string `json:"actual"`
	} `json:"integration"`
}

// unsupported is what prevents the commands from being separate actions.
type unsupported string

func (u unsupported) Error() string {
	return string(u)
}

// origin is which file of an element something is.
type origin struct {
	element, path string
	size          int64
}

type conversion struct {
	*bstbuild.Build
	output string
	// directory is what integration-stand-in writes to.
	directory string
	origins   map[bstbuild.Identity]origin
	generated map[string]map[string]string
	// indexes is what each action does, and byOutput the number of the one that writes a path.
	indexes  []map[string]any
	byOutput map[string]int
	stored   map[string]int
}

// addOrigins finds out which files the sandbox has.
func (c *conversion) addOrigins() error {
	for name, a := range c.Artifacts {
		paths, err := a.Files()
		if err != nil {
			return err
		}
		for _, file := range paths {
			full := a.Path + "/files/" + file
			info, err := os.Lstat(full)
			if err != nil {
				return err
			}
			id, _ := bstbuild.Identify(full)
			c.origins[id] = origin{name, file, info.Size()}
		}
	}
	// Others are in place of some placeholders.
	var result error
	return errors.Join(c.Placeholders(func(name, file, _ string) {
		full, err := c.Stage.Locate(file)
		if err != nil {
			result = err
			return
		}
		info, err := os.Lstat(full)
		if err != nil || !info.Mode().IsRegular() {
			return
		}
		id, _ := bstbuild.Identify(full)
		if _, exists := c.origins[id]; !exists {
			c.origins[id] = origin{name, trimRoot(file), info.Size()}
		}
	}), result)
}

func trimRoot(file string) string {
	for len(file) > 0 && file[0] == '/' {
		file = file[1:]
	}
	return file
}

// originOf returns which element has a file. It is nil if a command wrote it.
func (c *conversion) originOf(full string) *origin {
	id, ok := bstbuild.Identify(full)
	if !ok {
		return nil
	}
	result, ok := c.origins[id]
	if info, err := os.Lstat(full); !ok || err != nil || info.Size() != result.size {
		return nil
	}
	return &result
}

// isActual returns whether an element has the actual file, given its path in there.
func (c *conversion) isActual(name, file string) (bool, error) {
	a := c.Artifacts[name]
	if a.Interface == nil {
		return true, nil
	}
	if c.generated[name] == nil {
		generated := map[string]string{}
		if err := pyjson.ReadFile(a.Path+"/generated.json", &generated); err != nil {
			return false, err
		}
		c.generated[name] = generated
	}
	_, isPlaceholder := a.Interface.Placeholders[file]
	_, isGenerated := c.generated[name][file]
	return !isPlaceholder && !isGenerated, nil
}

// store copies a file to the output, and returns its name.
func (c *conversion) store(directory, source string) (string, error) {
	name := strconv.Itoa(c.stored[directory])
	c.stored[directory]++
	return name, files.Copy(source, c.output+"/"+directory+"/"+name)
}

// location is where a file of the image comes from.
type location map[string]any

func (c *conversion) describeFile(full string) (location, error) {
	if o := c.originOf(full); o != nil {
		return location{"element": o.element, "path": o.path}, nil
	}
	written, err := written(full)
	if err != nil {
		return nil, err
	}
	if written == "" {
		name, err := c.store("created", full)
		return location{"created": name}, err
	}
	index, ok := c.byOutput[written]
	if !ok {
		return nil, unsupported("There is no telling what created " + written)
	}
	return location{"index": index, "path": written}, nil
}

// describe writes what the image consists of.
func (c *conversion) describe(root string) error {
	directories, links := []string{}, map[string]string{}
	described, indexes := map[string]location{}, map[string]location{}
	if err := artifact.Walk(root, func(name string, entry fs.DirEntry) error {
		var err error
		switch {
		case entry.Type()&fs.ModeSymlink != 0:
			links[name], err = os.Readlink(root + "/" + name)
		case entry.IsDir():
			directories = append(directories, name)
			if index, ok := c.byOutput["/"+name]; ok {
				indexes[name] = location{"index": index, "path": "/" + name}
			}
		default:
			described[name], err = c.describeFile(root + "/" + name)
		}
		return err
	}); err != nil {
		return err
	}
	slices.Sort(directories)
	return errors.Join(
		pyjson.WriteFile(c.output+"/indexes.json", c.selectIndexes(described, indexes)),
		pyjson.WriteFile(c.output+"/image.json", map[string]any{
			"directories": directories, "files": described, "indexes": indexes, "links": links,
		}))
}

// selectIndexes returns those of which the image has output, and gives these new numbers.
func (c *conversion) selectIndexes(lists ...map[string]location) []map[string]any {
	used := map[int]bool{}
	for _, list := range lists {
		for _, l := range list {
			if index, ok := l["index"].(int); ok {
				used[index] = true
			}
		}
	}
	result, numbers := []map[string]any{}, map[int]int{}
	for index, description := range c.indexes {
		if used[index] {
			numbers[index] = len(result)
			result = append(result, description)
		}
	}
	for _, list := range lists {
		for _, l := range list {
			if index, ok := l["index"].(int); ok {
				l["index"] = numbers[index]
			}
		}
	}
	return result
}

func (c *conversion) convert() error {
	if !sandbox.Available() {
		return unsupported("There are no user namespaces")
	}
	for _, l := range c.Element.Layout {
		if l.Directory != "/" {
			return unsupported("Elements are in another location")
		}
	}
	if err := os.Mkdir(c.directory+"/inputs", 0o755); err != nil {
		return err
	}
	c.Staged, c.Integrated = c.addOrigins, c.addIndexes
	here, err := os.Getwd()
	if err != nil {
		return err
	}
	root, err := images.Kinds["compose"](c.Build, here+"/result")
	if err != nil {
		return err
	}
	return c.describe(root)
}

func run(log *os.File, arguments []string) error {
	o := &options{}
	if err := pyjson.ReadFile(arguments[0], o); err != nil {
		return err
	}
	rootfs, err := filepath.Abs(arguments[1])
	if err != nil {
		return err
	}
	output, err := filepath.Abs(arguments[2])
	if err != nil {
		return err
	}
	if err := os.MkdirAll(output, 0o755); err != nil {
		return err
	}
	artifacts, err := artifact.LoadAll(arguments[3:])
	if err != nil {
		return err
	}
	b, err := bstbuild.New(o.Element, bstbuild.Paths{Rootfs: rootfs, Tracer: o.Integration.Tools + "/build-tracer"}, artifacts, log)
	if err != nil {
		return err
	}
	b.UseIntegration(&bstbuild.Integration{
		StandIn: o.Integration.Tools + "/integration-stand-in", Actual: o.Integration.Actual,
		// What this writes can be left for later as well, as nothing here uses it.
		WithoutLibraryCache: true,
	})
	c := &conversion{
		Build: b, output: output, directory: bstbuild.NewObserver(b).Directory, origins: map[bstbuild.Identity]origin{},
		generated: map[string]map[string]string{}, byOutput: map[string]int{}, stored: map[string]int{},
	}
	needed, err := b.Attempt(c.convert)
	var reason unsupported
	if errors.As(err, &reason) {
		return errors.Join(
			os.RemoveAll(output), os.MkdirAll(output, 0o755), pyjson.WriteFile(output+"/unsupported.json", string(reason)))
	}
	if err == nil && len(needed) > 0 {
		return pyjson.WriteFile(output+"/needed.json", needed)
	}
	return err
}

func main() {
	program.Main(func(log *os.File) error {
		if len(os.Args) < 4 {
			return fmt.Errorf("usage: %s <options.json> <rootfs> <output> [<name>=<path>...]", os.Args[0])
		}
		return run(log, os.Args[1:])
	})
}
