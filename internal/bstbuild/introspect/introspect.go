package introspect

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/narrow"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// Conversion runs the commands of an element without its build system.
type Conversion struct {
	*bstbuild.Observer
	Options *Options
	// Converter is the path of the program. Others can be next to it.
	Converter string
	// Sources is what narrow-sources wrote.
	Sources string
	Output  string
	// Dependencies are there once the converter needs these.
	Dependencies *Dependencies
	// Needed has names of elements, and of programs that integration commands run, that
	// turned out to be needed in addition to what Used tells.
	Needed map[string]bool
	Hooks  Hooks

	environment map[string]string
	remaining   []string
	git         string
}

// Hooks are what programs in this module do differently.
type Hooks struct {
	// StageDependencies does so. By default, this is what builds do.
	StageDependencies func() error
	// AddSources adds sources to those that narrow-sources wrote.
	AddSources func(root string) error
	// Run runs a command of this element, or an integration command of another.
	Run func(command string, environment map[string]string, directory string) error
	// Original returns where a source file is as it was.
	Original func(name string) string
	// LacksCode returns whether not all of a source file that commands changed is there.
	LacksCode func(name, full string) (bool, error)
	// Programs returns the names of programs that rules may run.
	Programs func(rules []string) (map[string]bool, error)
	// UsesLibraries returns a function that tells whether commands in build files run what
	// needs the libraries of an element, in addition to what Programs returns.
	UsesLibraries func(text string) func(element string) bool
	// UsedHeaders returns names of elements with headers that the targets need, but don't
	// refer to.
	UsedHeaders func() ([]string, error)
}

// New prepares a conversion.
func New(options *Options, converter string, paths bstbuild.Paths, artifacts map[string]*artifact.Artifact, log *os.File) (*Conversion, error) {
	output, sources := paths.Output, paths.Sources
	var integration *bstbuild.Integration
	if i := options.Integration; i != nil {
		paths.Tracer = i.Tools + "/build-tracer"
		integration = &bstbuild.Integration{Replay: i.Tools + "/integration-replay", Plan: i.Plan, Actual: i.Actual}
	}
	b, err := bstbuild.New(&options.Element.Element, paths, artifacts, log)
	if err != nil {
		return nil, err
	}
	if integration != nil {
		b.UseIntegration(integration)
	}
	c := &Conversion{
		Observer: bstbuild.NewObserver(b), Options: options, Converter: converter,
		Sources: sources, Output: output, Needed: map[string]bool{},
	}
	c.git = c.Directory + "/git"
	c.Hooks = Hooks{
		StageDependencies: b.StageDependencies,
		AddSources:        func(string) error { return nil },
		Run:               c.runUntilConverted,
		Original:          func(name string) string { return sources + "/tree/" + name },
		LacksCode:         lacksCode,
		Programs:          c.words,
		UsesLibraries:     func(string) func(string) bool { return func(string) bool { return false } },
		UsedHeaders:       c.usedHeaders,
	}
	return c, nil
}

// SourceRoot returns where the sources are.
func (c *Conversion) SourceRoot() (string, error) {
	return c.locate(c.Element.BuildRoot)
}

// InstallRoot returns where the element installs its files.
func (c *Conversion) InstallRoot() (string, error) {
	return c.locate(c.Element.InstallRoot)
}

func (c *Conversion) locate(directory string) (string, error) {
	name, err := c.Stage.Directory(directory)
	return c.Stage.Root + "/" + name, err
}

func (c *Conversion) isFinished() bool {
	return artifact.Exists(c.Directory + "/status")
}

// runUntilConverted ignores that a command fails once the converter has run.
func (c *Conversion) runUntilConverted(command string, environment map[string]string, directory string) error {
	err := c.Run(command, environment, directory, nil)
	if err != nil && c.isFinished() {
		return nil
	}
	return err
}

// StageForCommands stages all that commands need.
func (c *Conversion) StageForCommands() error {
	if err := c.Hooks.StageDependencies(); err != nil {
		return err
	}
	if err := c.Integrate(c.Hooks.Run); err != nil {
		return err
	}
	e := c.Element
	for _, name := range []string{"/proc", "/dev", "/tmp", e.Directory, e.InstallRoot} {
		if _, err := c.Stage.Directory(name); err != nil {
			return err
		}
	}
	if err := c.stageSources(); err != nil {
		return err
	}
	if _, err := c.Stage.Directory(e.Directory); err != nil {
		return err
	}
	return c.useGitStandIn()
}

func (c *Conversion) stageSources() error {
	root, err := c.SourceRoot()
	if err != nil {
		return err
	}
	if err := files.CopyTree(c.Sources+"/tree", root); err != nil {
		return err
	}
	var links map[string]string
	if err := pyjson.ReadFile(c.Sources+"/links.json", &links); err != nil {
		return err
	}
	for name, target := range links {
		full := root + "/" + pyjson.Decode(name)
		if err := errors.Join(os.MkdirAll(path.Dir(full), 0o755), os.Symlink(pyjson.Decode(target), full)); err != nil {
			return err
		}
	}
	if err := c.Hooks.AddSources(root); err != nil {
		return err
	}
	if err := c.stageGit(root); err != nil {
		return err
	}
	if err := files.SetTimes(root); err != nil {
		return err
	}
	c.Log("Staged sources")
	return nil
}

// stageGit has directories with a Git repository look like that. They only have one if
// git needs it.
func (c *Conversion) stageGit(root string) error {
	var repositories []string
	if err := pyjson.ReadFile(c.Sources+"/repositories.json", &repositories); err != nil {
		return err
	}
	for _, name := range repositories {
		if err := os.MkdirAll(root+"/"+pyjson.Decode(name)+"/.git", 0o755); err != nil {
			return err
		}
	}
	git := c.Options.Git
	if git.Repositories != "" {
		if err := files.CopyTree(git.Repositories, root); err != nil {
			return err
		}
		repositories, err := narrow.Repositories(root)
		if err != nil {
			return err
		}
		for _, name := range repositories {
			// Bonanza does not preserve empty directories.
			for _, directory := range []string{"refs/heads", "refs/tags", "objects/info", "objects/pack"} {
				if err := os.MkdirAll(root+"/"+name+"/.git/"+directory, 0o755); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if git.Descriptions == "" {
		return nil
	}
	var descriptions map[string]struct {
		Commits []struct {
			Hash string `json:"hash"`
		} `json:"commits"`
	}
	if err := pyjson.ReadFile(git.Descriptions, &descriptions); err != nil {
		return err
	}
	for name, repository := range descriptions {
		if len(repository.Commits) == 0 {
			return fmt.Errorf("%s has no commits", name)
		}
		// Some build systems read this without git.
		if err := os.WriteFile(root+"/"+name+"/.git/HEAD", []byte(repository.Commits[0].Hash+"\n"), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// useGitStandIn has git-stand-in take the place of git, unless that couldn't answer a
// question before.
func (c *Conversion) useGitStandIn() error {
	git := c.Options.Git
	if git.Actual {
		return nil
	}
	if err := files.Copy(git.StandIn, c.git+"/git-stand-in"); err != nil {
		return err
	}
	if err := os.WriteFile(c.git+"/sources", []byte(c.Element.BuildRoot), 0o644); err != nil {
		return err
	}
	if git.Descriptions != "" {
		if err := files.Copy(git.Descriptions, c.git+"/descriptions.json"); err != nil {
			return err
		}
	}
	const standIn = bstbuild.Tracked + "/git/git-stand-in"
	replaced := false
	for _, directory := range bstbuild.ToolDirectories {
		full, err := c.Stage.Locate(directory + "/git")
		if err != nil {
			return err
		}
		// One directory can be a symlink to the other.
		if target, err := os.Readlink(full); !artifact.Exists(full) || err == nil && target == standIn {
			continue
		}
		if err := errors.Join(os.Remove(full), os.Symlink(standIn, full)); err != nil {
			return err
		}
		replaced = true
	}
	if !replaced || git.Descriptions != "" {
		return nil
	}
	root, err := c.SourceRoot()
	if err != nil {
		return err
	}
	repositories, err := narrow.Repositories(root)
	if err != nil || len(repositories) == 0 {
		return err
	}
	if uses, err := narrow.UsesGit(root); err != nil || !uses {
		return err
	}
	// Don't wait until something does.
	c.Needed[bstbuild.GitPrefix+"description"] = true
	return errors.New("the sources mention Git")
}

// addGitNeeded adds what questions need that git-stand-in couldn't answer.
func (c *Conversion) addGitNeeded(needed map[string]bool) error {
	questions, err := bstbuild.ReadLines[struct {
		Arguments []string `json:"argv"`
		Needs     string   `json:"needs"`
		Reason    string   `json:"reason"`
	}](c.git + "/unanswered")
	for _, question := range questions {
		quoted := make([]string, 0, len(question.Arguments))
		for _, argument := range question.Arguments {
			quoted = append(quoted, bstbuild.Quote(argument))
		}
		c.Log("git %s: %s", strings.Join(quoted, " "), question.Reason)
		needed[bstbuild.GitPrefix+question.Needs] = true
	}
	return err
}

// Execute converts an element whose build system tells what it would build.
func (c *Conversion) Execute() error {
	if err := errors.Join(os.Mkdir(c.Directory+"/bin", 0o755), os.Mkdir(c.Directory+"/ld", 0o755)); err != nil {
		return err
	}
	err := c.convert()
	if isDueToWorker(err) {
		return err
	}
	// It may be due to a placeholder that a command failed.
	if needed, neededErr := c.ReportNeeded(); needed || neededErr != nil {
		return neededErr
	}
	if err != nil {
		return err
	}
	if err := c.Collect(); err != nil {
		return err
	}
	if !artifact.Exists(c.Directory+"/bundle") || artifact.Exists(c.Output+"/failure.json") {
		return nil
	}
	return c.install()
}

func (c *Conversion) convert() error {
	if err := c.StageForCommands(); err != nil {
		return err
	}
	if err := files.Copy(c.Converter, c.Directory+"/"+path.Base(c.Converter)); err != nil {
		return err
	}
	wrapper, ok := wrappers[path.Base(c.Converter)]
	if !ok {
		return fmt.Errorf("there is no wrapper for %s", c.Converter)
	}
	if err := files.WriteProgram(c.Directory+"/bin/"+wrapper.program, format(
		wrapper.script, bstbuild.Tracked, "/usr/bin/"+wrapper.program,
		bstbuild.Quote(c.Element.BuildRoot), bstbuild.Quote(c.Options.PackagePath))); err != nil {
		return err
	}
	if err := c.WrapLinkers(); err != nil {
		return err
	}
	if err := c.WriteManifest(); err != nil {
		return err
	}
	c.environment = artifact.Environment(c.Element.Public)
	if _, ok := c.environment["PATH"]; !ok {
		c.environment["PATH"] = "/usr/bin:/usr/sbin"
	}
	c.environment["PATH"] = bstbuild.Tracked + "/bin:" + c.environment["PATH"]
	environment := WithLinkers(c.environment)
	for i, command := range c.Element.Commands {
		if err := c.Hooks.Run(command, environment, c.Element.Directory); err != nil {
			return err
		}
		if c.isFinished() {
			c.remaining = c.Element.Commands[i+1:]
			return nil
		}
	}
	return pyjson.WriteFile(c.Directory+"/failure.json", map[string]any{
		"tier": 1, "code": "build-system-not-used", "message": "No command runs " + wrapper.program,
	})
}

// WriteManifest finds the dependencies, and writes the imports manifest for converters.
func (c *Conversion) WriteManifest() error {
	var err error
	if c.Dependencies, err = FindDependencies(c.Build, c.Options); err != nil {
		return err
	}
	return pyjson.WriteFile(c.Directory+"/imports.json", c.Dependencies.Manifest())
}

// WithLinkers adds to an environment what has compilers use WrapLinkers.
func WithLinkers(environment map[string]string) map[string]string {
	environment = maps.Clone(environment)
	environment["COMPILER_PATH"] = bstbuild.Tracked + "/ld"
	return environment
}

// WrapLinkers has linkers tell what they failed to link, if compilers look for them in
// the directory ld.
func (c *Conversion) WrapLinkers() error {
	for _, linker := range []string{"ld", "ld.bfd", "ld.gold", "ld.lld"} {
		full, err := c.Stage.Locate("/usr/bin/" + linker)
		if err != nil {
			return err
		}
		if _, err := os.Stat(full); err != nil {
			continue
		}
		if err := files.WriteProgram(c.Directory+"/ld/"+linker, format(linkerScript, bstbuild.Tracked, linker)); err != nil {
			return err
		}
	}
	return nil
}

func appendFile(from, to string) error {
	data, err := os.ReadFile(from)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	file, err := os.OpenFile(to, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	return errors.Join(err, file.Close())
}

// CollectMessages has the messages of failures where ReportNeeded looks for them.
//
// These are the logs of configure scripts, and others in the directory that this gets
// the names of, with where to add these.
func (c *Conversion) CollectMessages(others map[string]string) error {
	root, err := c.SourceRoot()
	if err != nil {
		return err
	}
	for _, name := range artifact.SortedKeys(others) {
		if err := appendFile(c.Directory+"/"+name, c.Directory+"/"+others[name]); err != nil {
			return err
		}
	}
	return files.Visit(root, func(name string, entry fs.DirEntry) error {
		if entry.Name() != "config.log" || !artifact.IsFile(root+"/"+name) {
			return nil
		}
		return appendFile(root+"/"+name, c.Directory+"/configure-log")
	})
}

var placeholderMessage = regexp.MustCompile(`#error placeholder of (\S+)`)

// allNeeded returns the names of all that needs to be built, as placeholders don't suffice.
func (c *Conversion) allNeeded() (map[string]bool, error) {
	needed, err := c.Used()
	if err != nil {
		return nil, err
	}
	maps.Copy(needed, c.Needed)
	if err := c.addGitNeeded(needed); err != nil {
		return nil, err
	}
	if err := c.addFailedLinks(needed); err != nil {
		return nil, err
	}
	for _, name := range []string{"configure-log", "log"} {
		data, err := os.ReadFile(c.Directory + "/" + name)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		for _, match := range placeholderMessage.FindAllSubmatch(data, -1) {
			if element := string(match[1]); !needed[element] {
				c.Log("Needs %s, as a source includes a placeholder", element)
				needed[element] = true
			}
		}
	}
	return needed, nil
}

func (c *Conversion) addFailedLinks(needed map[string]bool) error {
	data, err := os.ReadFile(c.Directory + "/failed_links")
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	libraries, err := c.Libraries()
	if err != nil {
		return err
	}
	for argument := range strings.SplitSeq(string(data), "\n") {
		names := []string{filepath.Base(argument)}
		if name, ok := strings.CutPrefix(argument, "-l:"); ok {
			names = []string{name}
		} else if name, ok := strings.CutPrefix(argument, "-l"); ok {
			names = []string{"lib" + name + ".so", "lib" + name + ".a"}
		}
		for _, name := range names {
			for _, element := range libraries[name] {
				if !needed[element] && !c.Artifacts[element].Built {
					c.Log("Needs %s, as a link with %s failed", element, argument)
				}
				needed[element] = true
			}
		}
	}
	return nil
}

// ReportNeeded writes which elements need to be built, if any do.
func (c *Conversion) ReportNeeded() (bool, error) {
	needed, err := c.allNeeded()
	if err != nil || len(needed) == 0 {
		return false, err
	}
	return true, c.WriteNeeded(c.Output+"/needed.json", needed)
}

func lacksCode(name, full string) (bool, error) {
	data, err := os.ReadFile(full)
	// Unless all of it got generated again.
	return narrow.Code.MatchString(name) && !narrow.Generated.Match(data), err
}

func (c *Conversion) usedHeaders() ([]string, error) {
	if path.Base(c.Converter) == "convert-element-cargo" {
		return []string{}, nil
	}
	root, err := c.SourceRoot()
	if err != nil {
		return nil, err
	}
	return c.Dependencies.Used(root)
}

// readJSON is for files that converters write, whose strings can have any characters.
func readJSON(name string, value any) error {
	file, err := os.Open(name)
	if err != nil {
		return err
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	decoder.UseNumber()
	if err := decoder.Decode(value); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}
