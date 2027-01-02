// Package bstbuild builds BuildStream elements with their own commands, in the
// sandbox that BuildStream would use.
//
// The sandbox is a directory that has hard links to the files of all
// dependencies. They are read-only, which protects the originals.
//
// Most elements only use a few of these dependencies. So the others may be
// there as an interface, that has placeholders for files that need to be built.
// See partial.go for how that works. The result is the same as with artifacts.
package bstbuild

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/sandbox"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/source"
)

// Location is a directory, and the names of elements to stage there.
type Location struct {
	Directory string
	Elements  []string
}

// UnmarshalJSON decodes a list of both.
func (l *Location) UnmarshalJSON(data []byte) error {
	fields := []any{&l.Directory, &l.Elements}
	return json.Unmarshal(data, &fields)
}

// Element is an element in the format of resolve.py. It has the fields that its
// type needs.
type Element struct {
	Type            string                       `json:"type"`
	Unsupported     any                          `json:"unsupported"`
	Public          map[string]any               `json:"public"`
	Layout          []Location                   `json:"layout"`
	Sources         []source.Source              `json:"sources"`
	Commands        []string                     `json:"commands"`
	Directory       string                       `json:"directory"`
	BuildRoot       string                       `json:"build-root"`
	InstallRoot     string                       `json:"install-root"`
	Source          string                       `json:"source"`
	Target          string                       `json:"target"`
	Include         []string                     `json:"include"`
	Exclude         []string                     `json:"exclude"`
	IncludeOrphans  bool                         `json:"include-orphans"`
	PassIntegration bool                         `json:"pass-integration"`
	Integrate       bool                         `json:"integrate"`
	Files           map[string]string            `json:"files"`
	Path            string                       `json:"path"`
	ComponentType   string                       `json:"component-type"`
	ComponentIDs    []string                     `json:"component-ids"`
	Metadata        map[string]map[string]string `json:"metadata"`
	// Order has the names of those in the layout, with what builds others first.
	Order []string `json:"order"`

	// What its commands run with, and these, which can depend on the worker.
	environment       map[string]string
	commandsToExecute []string
}

// Kind creates what an element of some type installs. It may use the given
// path for that, which doesn't exist yet, and returns where it is.
type Kind func(b *Build, result string) (string, error)

var kinds = map[string]Kind{
	"build":  (*Build).buildCommands,
	"files":  (*Build).buildFiles,
	"filter": (*Build).buildFilter,
	"import": (*Build).buildImport,
	"script": (*Build).buildCommands,
	"stack": func(_ *Build, result string) (string, error) {
		return result, os.Mkdir(result, 0o755)
	},
}

// Paths are the directories that a build uses.
type Paths struct {
	// Sources has those of the element, by index. See the package source.
	Sources string
	// Rootfs has proot, and tools to use outside of the sandbox.
	Rootfs string
	Output string
	// Stage is where to create the sandbox. By default that's the directory stage.
	Stage string
	// Recording is where to write that. It is optional.
	Recording string
	// Tracer is the path of build-tracer, which Recording and placeholders need.
	Tracer string
	// SourcePrograms are the directories with programs for kinds of sources.
	SourcePrograms []string
}

// Build is a build of a single element.
type Build struct {
	Element   *Element
	Artifacts map[string]*artifact.Artifact
	// Stage is the root directory of the sandbox.
	Stage *artifact.Tree
	// Staged and Integrated are for programs that find out more about the sandbox, once it
	// has the dependencies, and once their integration commands have run.
	Staged, Integrated func() error

	paths       Paths
	log         io.Writer
	started     time.Time
	temporary   string
	binds       map[string]string
	tools       *sandbox.Proot
	interfaces  tracker
	integration *Integration
}

// New prepares a build.
func New(element *Element, paths Paths, artifacts map[string]*artifact.Artifact, log io.Writer) (*Build, error) {
	if paths.Stage == "" {
		here, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		paths.Stage = here + "/stage"
	}
	temporary, err := os.MkdirTemp("", "bst-")
	if err != nil {
		return nil, err
	}
	stage, err := artifact.NewTree(paths.Stage)
	if err != nil {
		return nil, err
	}
	b := &Build{
		Element: element, Artifacts: artifacts, Stage: stage,
		paths: paths, log: log, started: time.Now(), temporary: temporary,
		binds: map[string]string{"/proc": "/proc", "/dev": "/dev", temporary: "/tmp"},
		tools: &sandbox.Proot{Rootfs: paths.Rootfs, Temporary: temporary, Output: log},
	}
	return b, b.interfaces.prepare(b)
}

// Log writes a message, with the time since the start.
func (b *Build) Log(format string, arguments ...any) {
	fmt.Fprintf(b.log, "[%7.1f] %s\n", time.Since(b.started).Seconds(), fmt.Sprintf(format, arguments...))
}

// Run runs a command of this element, or an integration command of another.
func (b *Build) Run(command string, environment map[string]string, directory string) error {
	return b.interfaces.run(b, command, environment, directory)
}

// execute runs a command. Wrapper is what to run it with, if anything.
func (b *Build) execute(command string, environment map[string]string, directory string, wrapper []string) error {
	first, _, _ := strings.Cut(strings.TrimSpace(command), "\n")
	b.Log("+ %s", first[:min(len(first), 200)])
	c := sandbox.Command{
		Root: b.Stage.Root, Binds: b.binds, Directory: directory, Environment: environment, Output: b.log,
		Arguments: slices.Concat(wrapper, []string{"/bin/sh", "-e", "-c", command + "\n"}),
	}
	if sandbox.Available() {
		return sandbox.Run(c)
	}
	c.Binds = nil
	return b.tools.Run(c)
}

// Everywhere returns the elements in the sandbox, with where these are.
func (b *Build) everywhere(visit func(location, name string) error) error {
	for _, location := range b.Element.Layout {
		for _, name := range location.Elements {
			if err := visit(location.Directory, name); err != nil {
				return err
			}
		}
	}
	return nil
}

// StageDependencies puts all dependencies in the sandbox.
func (b *Build) StageDependencies() error {
	if err := b.everywhere(func(location, name string) error {
		a := b.Artifacts[name]
		if a == nil {
			return fmt.Errorf("the artifact of %s is missing", name)
		}
		if err := a.Stage(b.Stage, location, nil); err != nil {
			return fmt.Errorf("staging %s: %w", name, err)
		}
		return nil
	}); err != nil {
		return err
	}
	b.Log("Staged dependencies")
	if err := b.interfaces.stage(b); err != nil || b.Staged == nil {
		return err
	}
	return b.Staged()
}

// Integrate runs the integration commands of dependencies.
func (b *Build) Integrate() error {
	return b.integrate(func(*artifact.Artifact) bool { return true })
}

// IntegrateBuilt runs those of dependencies that aren't there as an interface. These can't
// depend on what the others would do.
func (b *Build) IntegrateBuilt() error {
	return b.integrate(func(a *artifact.Artifact) bool { return a.Interface == nil || a.Built })
}

func (b *Build) integrate(includes func(a *artifact.Artifact) bool) error {
	restore, err := b.interfaces.replaceTools(b)
	if err == nil {
		err = b.everywhere(func(location, name string) error {
			if location != "/" {
				return nil
			}
			a := b.Artifacts[name]
			if !includes(a) {
				return nil
			}
			for _, command := range a.IntegrationCommands() {
				if err := b.Run(command, a.Environment(), "/"); err != nil {
					return err
				}
			}
			return nil
		})
	}
	err = errors.Join(err, restore())
	// They may have replaced directories.
	b.Stage.Forget()
	if err := b.interfaces.integrated(b, err); err != nil || b.Integrated == nil {
		return err
	}
	return b.Integrated()
}

func (b *Build) stageSources(directory string) error {
	root, err := b.Stage.Directory(directory)
	if err != nil {
		return err
	}
	stager := source.Stager{Sources: b.paths.Sources, Programs: b.paths.SourcePrograms, Tools: b.tools}
	if err := stager.Stage(b.Element.Sources, b.Stage.Root+"/"+root); err != nil {
		return err
	}
	b.Log("Staged sources")
	return nil
}

// jobserver is where commands find that of the worker.
const jobserver = "/.jobserver"

// jobserverTools has what the versions of tools that support it contain. Others
// fail or ignore it.
var jobserverTools = map[string]string{"make": "fifo:%s", "ninja": "jobserver-auth="}

var (
	workerFlags  = regexp.MustCompile(`\A(-j(\d+) --jobserver-auth=fifo:)(/.+)/([^/]+)\z`)
	ninjaCommand = regexp.MustCompile(`(?m)^(.*\bninja\b.*) -j \$\{JOBS\}`)
)

// useJobserver has commands share the processors of the worker with those of
// other elements.
//
// Elements specify a fixed number of jobs. That is used if the worker does not
// have a jobserver, or if the element has tools that don't support it.
func (b *Build) useJobserver() error {
	environment := b.Element.environment
	flags := workerFlags.FindStringSubmatch(os.Getenv("MAKEFLAGS"))
	jobs, ok := environment["MAKEFLAGS"]
	if !ok {
		if jobs, ok = environment["JOBS"]; !ok {
			jobs = "1"
		}
	}
	if flags == nil || strings.TrimPrefix(jobs, "-j") == "1" || !sandbox.Available() {
		return nil
	}
	for tool, content := range jobserverTools {
		path, err := b.Stage.Locate("/usr/bin/" + tool)
		if err != nil {
			return err
		}
		// A placeholder does not tell whether the tool has support for it.
		if _, err := os.Stat(path); err != nil || b.interfaces.isPlaceholder(b, "/usr/bin/"+tool) {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !strings.Contains(string(data), content) {
			return nil
		}
	}
	b.binds[flags[3]] = jobserver
	environment["MAKEFLAGS"] = flags[1] + jobserver + "/" + flags[4]
	environment["CARGO_BUILD_JOBS"] = flags[2]
	// Tools ignore the jobserver if the number of jobs is given.
	if strings.HasPrefix(environment["JOBS"], "-j") {
		environment["JOBS"] = ""
	}
	for i, command := range b.Element.commandsToExecute {
		b.Element.commandsToExecute[i] = ninjaCommand.ReplaceAllString(command, "$1")
	}
	b.Log("Using the jobserver of the worker, which has %s slots", flags[2])
	return nil
}

func (b *Build) buildCommands(string) (string, error) {
	e := b.Element
	if err := b.StageDependencies(); err != nil {
		return "", err
	}
	if err := b.Integrate(); err != nil {
		return "", err
	}
	// /tmp is a mount point.
	for _, name := range []string{"/proc", "/dev", "/tmp", e.Directory, e.InstallRoot} {
		if _, err := b.Stage.Directory(name); err != nil {
			return "", err
		}
	}
	e.environment = artifact.Environment(e.Public)
	e.commandsToExecute = slices.Clone(e.Commands)
	if e.Type == "build" {
		if err := b.stageSources(e.BuildRoot); err != nil {
			return "", err
		}
		if _, err := b.Stage.Directory(e.Directory); err != nil {
			return "", err
		}
		if err := b.useJobserver(); err != nil {
			return "", err
		}
	}
	if err := b.runCommands(); err != nil {
		return "", err
	}
	root, err := b.Stage.Directory(e.InstallRoot)
	return b.Stage.Root + "/" + root, err
}

func (b *Build) runCommands() error {
	defer b.Stage.Forget()
	if b.paths.Recording != "" {
		return b.record()
	}
	for _, command := range b.Element.commandsToExecute {
		if err := b.Run(command, b.Element.environment, b.Element.Directory); err != nil {
			return err
		}
	}
	return nil
}

func (b *Build) buildImport(result string) (string, error) {
	if err := b.stageSources("input"); err != nil {
		return "", err
	}
	tree, err := artifact.NewTree(result)
	if err != nil {
		return "", err
	}
	target, err := tree.Directory(b.Element.Target)
	if err != nil {
		return "", err
	}
	full := strings.TrimSuffix(result+"/"+target, "/")
	if err := os.RemoveAll(full); err != nil {
		return "", err
	}
	input := strings.TrimSuffix(b.Stage.Root+"/input/"+strings.Trim(b.Element.Source, "/"), "/")
	return result, os.Rename(input, full)
}

func (b *Build) buildFilter(result string) (string, error) {
	e := b.Element
	a := b.Artifacts[e.Layout[0].Elements[0]]
	selected, err := a.Filter(e.Include, e.Exclude, e.IncludeOrphans)
	if err != nil {
		return "", err
	}
	tree, err := artifact.NewTree(result)
	if err != nil {
		return "", err
	}
	if e.PassIntegration {
		e.Public = maps.Clone(e.Public)
		e.Public["integration-commands"] = append(a.IntegrationCommands(), artifact.Strings(e.Public["integration-commands"])...)
	}
	return result, a.Stage(tree, "/", selected)
}

func (b *Build) buildFiles(result string) (string, error) {
	tree, err := artifact.NewTree(result)
	if err != nil {
		return "", err
	}
	for _, name := range artifact.SortedKeys(b.Element.Files) {
		full, err := tree.Locate(name)
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(full, []byte(b.Element.Files[name]), 0o644); err != nil {
			return "", err
		}
	}
	return result, nil
}

// Execute builds the element. If the result is a list of names, it isn't there:
// that needs more than an interface of these.
func (b *Build) Execute(kind Kind) ([]string, error) {
	return b.Attempt(func() error { return b.build(kind) })
}

// Attempt is like Execute, for a function that does something else than to build.
func (b *Build) Attempt(run func() error) ([]string, error) {
	defer os.RemoveAll(b.temporary)
	needed, err := b.interfaces.split(run())
	if err != nil {
		return nil, err
	}
	if len(needed) > 0 {
		b.Log("Needs to be built: %s", strings.Join(needed, " "))
		return b.interfaces.toBuild(b, needed), nil
	}
	b.Log("Done")
	return nil, nil
}

func (b *Build) build(kind Kind) error {
	if unsupported := b.Element.Unsupported; unsupported != nil && unsupported != "" && unsupported != false {
		return fmt.Errorf("not supported: %v", unsupported)
	}
	here, err := os.Getwd()
	if err != nil {
		return err
	}
	root, err := kind(b, here+"/result")
	if err != nil {
		return err
	}
	if err := b.interfaces.checkResult(b, root); err != nil {
		return err
	}
	return artifact.Collect(root, b.paths.Output, b.Element.Public)
}

// visitFiles calls a function for anything but directories.
func visitFiles(root string, visit func(full string) error) error {
	return artifact.Walk(root, func(name string, entry fs.DirEntry) error {
		if entry.IsDir() {
			return nil
		}
		return visit(root + "/" + name)
	})
}
