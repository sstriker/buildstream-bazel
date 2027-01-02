package bstbuild

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/units"
)

// Tracked is where the sandbox has files that tell what gets used.
const Tracked = tracked

// ToolDirectories are those in which integration commands have their programs.
var ToolDirectories = toolDirectories

const (
	// Integration precedes the name of a program that has to run, instead of having
	// placeholders of what it writes.
	IntegrationPrefix = integrationPrefix
	// GitPrefix precedes either "description" or "repository": see narrow-sources.
	GitPrefix = "git:"
)

// Observer finds out what commands need more than an interface of. As opposed to a
// build, that doesn't end once one uses a placeholder: a conversion may have a result
// nevertheless, and otherwise this knows more that is needed at once.
type Observer struct {
	*Build
	// Directory is where Tracked is outside of the sandbox.
	Directory string
	runs      int
}

// NewObserver has the placeholders of a build be observed.
func NewObserver(b *Build) *Observer {
	return &Observer{Build: b, Directory: b.interfaces.directory}
}

// Integrate runs integration commands, with placeholders of what they create if there is
// a plan. It uses a function for that, so that it can observe these as well.
func (o *Observer) Integrate(run func(command string, environment map[string]string, directory string) error) error {
	if o.integration != nil {
		if err := copyProgram(o.paths.Tracer, o.Directory+"/build-tracer"); err != nil {
			return err
		}
	}
	restore, err := o.interfaces.replaceTools(o.Build)
	if err == nil {
		err = o.everywhere(func(location, name string) error {
			if location != "/" {
				return nil
			}
			a := o.Artifacts[name]
			for _, command := range a.IntegrationCommands() {
				if err := run(command, a.Environment(), "/"); err != nil {
					return err
				}
			}
			return nil
		})
	}
	err = errors.Join(err, restore())
	o.Stage.Forget()
	if err != nil {
		return err
	}
	return o.interfaces.addIntegrated(o.Build)
}

// HasIntegrated returns whether there are placeholders of what integration commands create.
func (o *Observer) HasIntegrated() bool {
	return artifact.Exists(o.Directory + "/integration")
}

// TrackMarked returns what to run a command with, for Marked to tell which files with a
// marker it reads.
func (o *Observer) TrackMarked() []string {
	o.runs++
	return []string{
		tracked + "/build-tracer", "--marker", artifact.Marker,
		"--out-marked", fmt.Sprintf("%s/%d.marked", tracked, o.runs), "--",
	}
}

// Marked returns the names that follow the marker of files that commands read.
func (o *Observer) Marked() (map[string]bool, error) {
	result := names{}
	files, err := filepath.Glob(o.Directory + "/*.marked")
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		list, err := readList(file)
		if err != nil {
			return nil, err
		}
		for _, name := range list {
			result[name] = true
		}
	}
	return result, nil
}

// Execute runs a command without observing it.
func (o *Observer) Execute(command string, environment map[string]string, directory string, wrapper []string) error {
	return o.execute(command, environment, directory, wrapper)
}

// Run runs a command, for Used to tell which placeholders of libraries it loads.
func (o *Observer) Run(command string, environment map[string]string, directory string, wrapper []string) error {
	if len(wrapper) == 0 && o.HasIntegrated() {
		wrapper = o.TrackMarked()
	}
	environment = maps.Clone(environment)
	maps.Copy(environment, logLibraries)
	return o.execute(command, environment, directory, slices.Concat(wrapper, occupyDescriptors))
}

// Used returns the elements of which programs or libraries that are placeholders got
// used. That includes programs that integration commands need, in case of what these write.
func (o *Observer) Used() (map[string]bool, error) {
	result, err := o.Marked()
	if err != nil {
		return nil, err
	}
	maps.DeleteFunc(result, func(name string, _ bool) bool { return !strings.HasPrefix(name, integrationPrefix) })
	return o.interfaces.used(o.Build).add(result), nil
}

// ReadIntegrated returns the programs that create those files of a list by build-tracer
// that integration commands would write.
func (o *Observer) ReadIntegrated(list string) (map[string]bool, error) {
	result := map[string]bool{}
	if !o.HasIntegrated() {
		return result, nil
	}
	paths, err := readList(list)
	if errors.Is(err, fs.ErrNotExist) {
		return result, nil
	} else if err != nil {
		return nil, err
	}
	for _, name := range paths {
		full := o.Stage.Root + "/" + artifact.Follow(o.Stage.Root, name)
		if element := o.interfaces.files.get(full); strings.HasPrefix(element, integrationPrefix) {
			result[element] = true
		}
	}
	return result, nil
}

// IntegrationPlaceholder returns the program that creates a file, if that is a
// placeholder, or a copy of one.
func IntegrationPlaceholder(full string) string {
	return integrationPlaceholder(full)
}

// Placeholders calls a function for the placeholders of all interfaces, with
// the path in the sandbox.
func (b *Build) Placeholders(visit func(element, path, kind string)) error {
	return b.eachPlaceholder(func(name string, _ *artifact.Artifact, location, file, kind string) error {
		visit(name, strings.TrimRight(location, "/")+"/"+file, kind)
		return nil
	})
}

// Origin returns which dependency has a file, given its path in the sandbox without symlinks,
// and the path in there. The name is empty for what integration commands wrote.
func (o *Observer) Origin(resolved string) (element, file string) {
	return o.origin(resolved)
}

// placeholderLibrary is one of an interface.
type placeholderLibrary struct {
	element, directory, full string
}

// placeholderLibraries returns these by file name.
func (b *Build) placeholderLibraries() map[string][]placeholderLibrary {
	result := map[string][]placeholderLibrary{}
	_ = b.everywhere(func(location, name string) error {
		a := b.Artifacts[name]
		if a.Interface == nil {
			return nil
		}
		prefix := strings.TrimRight(location, "/")
		add := func(file string) {
			base := path.Base(file)
			result[base] = append(result[base], placeholderLibrary{name, prefix, prefix + "/" + file})
		}
		for file, kind := range a.Interface.Placeholders {
			if kind == "library" || kind == "link" {
				add(file)
			}
		}
		for link := range a.Links {
			if library.MatchString(link) {
				add(link)
			}
		}
		return nil
	})
	return result
}

// FailedLinks calls found for each argument of these links that can be a placeholder of a
// library. The linker looks for most by name. Those of a location other than the root, such
// as what a cross compiler links with, only count if the link refers to that directory.
func (b *Build) FailedLinks(links string, found func(element, argument string)) {
	libraries := b.placeholderLibraries()
	for link := range strings.SplitSeq("\n"+links, "\n"+units.LinkPrefix) {
		for argument := range strings.SplitSeq(link, "\n") {
			names := []string{path.Base(argument)}
			if name, ok := strings.CutPrefix(argument, "-l:"); ok {
				names = []string{name}
			} else if name, ok := strings.CutPrefix(argument, "-l"); ok {
				names = []string{"lib" + name + ".so", "lib" + name + ".a"}
			}
			for _, name := range names {
				for _, l := range libraries[name] {
					if strings.HasPrefix(argument, "/") {
						if artifact.Follow(b.Stage.Root, argument) == artifact.Follow(b.Stage.Root, l.full) {
							found(l.element, argument)
						}
					} else if strings.Contains(link, l.directory) {
						found(l.element, argument)
					}
				}
			}
		}
	}
}

// WriteNeeded writes the names of elements to build to a file. That includes what
// programs need that have to run.
func (o *Observer) WriteNeeded(file string, elements map[string]bool) error {
	const git = integrationPrefix + "git"
	list := artifact.SortedKeys(elements)
	if elements[GitPrefix+"repository"] {
		list = append(list, git)
	}
	needed := o.interfaces.toBuild(o.Build, list)
	return writeList(file, slices.DeleteFunc(needed, func(name string) bool { return name == git && !elements[git] }))
}

// LibraryName returns the name of the library that a path is of, without the prefix and
// extension, or an empty string for other files.
func LibraryName(name string) string {
	if match := library.FindStringSubmatch(name); match != nil {
		return match[1]
	}
	return ""
}

// ReadLines decodes a file with JSON on each line.
func ReadLines[T any](file string) ([]T, error) {
	f, err := os.Open(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	defer f.Close()
	var result []T
	for decoder := json.NewDecoder(f); decoder.More(); {
		var item T
		if err := decoder.Decode(&item); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		result = append(result, item)
	}
	return result, nil
}

// Content identifies what a file has, or a symlink refers to.
type Content = content

// Target returns what it refers to, if this is a symlink.
func (c content) Target() (string, bool) {
	return c.target, c.link
}

// Snapshot returns the contents of all files, except for those of Git repositories.
func Snapshot(root string) (map[string]Content, error) {
	return snapshot(root)
}
