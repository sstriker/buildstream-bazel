// Package dryrun converts an element by running its commands, but without compiling
// anything.
//
// This is for projects whose build system can't tell what it would build, which is
// the case for Make, scripts, and all that Autotools generates. While these run,
// compiler-stand-in takes the place of the compiler and linker. It is next to
// build-tracer and convert-element-trace. The latter gets what the former records,
// like it does for a recording of an actual build.
//
// The input and output are those of the package introspect. The sources are the ones
// that narrow-sources stages, so an edit of code doesn't repeat this. The build may need
// some of it though: to run a program that it compiles, or as something else than the
// compiler reads it. If so, the output just has needed_sources.json, with the names
// of these files. Installing a file as it is doesn't count, unless it is a header, so
// the interface has a placeholder for it. The option "kept" is a directory with the ones
// to add. These can use others in turn, so it can take a few attempts to know all of them.
// The output always has kept.json, with the names of files for which that was done. It also
// has used_sources.json, with those that it does need: of the ones that it has just because an
// earlier conversion needed these, and of the ones that it asks for.
//
// With the option "configured", this continues with what configure-element wrote there.
//
// Libtool, which is a shell script, takes longer than anything else that compiles. So
// libtool.sh does part of what it does.
//
// The same goes for input of tools like Bison. Compiler-stand-in takes the place of
// those in internal/recognize as well: these don't write actual code either. Targets
// that use such files get a rule that runs the commands which create them. If there
// can't be one, the output has the names of the sources that are needed to create
// the actual file. Other files that commands generate are part of the output.
//
// With the option "profile", the output has profile.json, which tells what commands
// spend their time on. As that differs each time, conversions shouldn't have it.
//
// With the option "units", the output has the directory units instead of BUILD files. It has
// what actions need to compile and link the files that the element installs: see the package
// units. The interface then doesn't depend on which targets there are.
//
// With the option "tests" as well, that isn't about what the element installs, but the tree
// that its tests run in: see the package builttree.
//
// This refuses to convert an element if a command uses compiled code in ways that
// could affect what gets built: then there has to be some.
package dryrun

import (
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/configure"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/introspect"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

//go:embed libtool.sh
var libtool []byte

const (
	// libtoolSettings is where the settings of a script that Libtool generated end.
	libtoolSettings = "\n# ### END LIBTOOL CONFIG\n"
	// libtoolLine has such a script use libtool.sh. Ones that got installed may still
	// have it.
	libtoolLine = "[ ! -e " + bstbuild.Tracked + "/libtool.sh ] || . " + bstbuild.Tracked + "/libtool.sh\n"
)

var (
	// subprograms are what compilers run, and other names of the stand-in.
	subprograms = []string{"cc1", "cc1plus", "cc1obj", "cc1objplus", "collect2", "create-library", "run-tests", "rustc-wrapper"}
	// runs has the programs that tools for generating code run in turn.
	runs = map[string][]string{"bison": {"m4"}, "flex": {"m4"}, "help2man": {"perl"}, "lex": {"m4"}, "yacc": {"m4"}}

	// readLists has build-tracer look at what the stand-in lists instead of all that it reads.
	readLists = []string{"--read-lists", bstbuild.Tracked + "/state/headers"}
	// createLibraries has build-tracer run the stand-in for libraries that commands load.
	createLibraries = []string{"--create-below", bstbuild.Tracked + "/state/libraries", "--create-with", bstbuild.Tracked + "/ld/create-library"}

	programOfProject = regexp.MustCompile(`\$\(execpath :([^)]*)`)
	usedRepository   = regexp.MustCompile(`@(bst_\w+)//:library_`)
)

type dryRun struct {
	*introspect.Conversion
	root string
	// commands are the ones that build the element, after those that configure it.
	commands []string
	// narrowed has the names of sources that lack their contents.
	narrowed map[string]bool
	// kept has those that have them because an earlier conversion needed that.
	kept map[string]bool
	// copied has those that configuring copied, of which nothing would notice that.
	copied map[string]bool
	// recipes has what placeholders of compiled files consist of, by their path.
	recipes map[string]string
	// wanted has the paths of files that a stand-in wrote and that got installed, by
	// their contents.
	wanted map[string]string
	// tools are those that generate code, which the stand-in takes the place of.
	tools []string
	// progress is for writing what this did, for another dry run to continue with, and
	// unfinished is from the one that this continues after.
	progress   *progress
	unfinished unfinished
}

// refusal is why an element can't be converted this way.
type refusal string

func (r refusal) Error() string {
	return string(r)
}

// Execute converts the element.
func Execute(conversion *introspect.Conversion) error {
	d := &dryRun{Conversion: conversion, commands: conversion.Element.Commands}
	names, err := readNames(d.Sources + "/narrowed.json")
	if err != nil {
		return err
	}
	d.narrowed = names
	if file := d.Sources + "/kept.json"; artifact.Exists(file) {
		if d.kept, err = readNames(file); err != nil {
			return err
		}
	}
	d.Hooks.AddSources = d.addKeptSources
	d.Hooks.Original = d.original
	d.Hooks.LacksCode = func(name, _ string) (bool, error) { return d.narrowed[name], nil }
	d.Hooks.Programs = d.programs
	d.Hooks.UsesLibraries = d.usesLibraries
	// The targets refer to these already.
	d.Hooks.UsedHeaders = func() ([]string, error) { return []string{}, nil }
	return d.execute()
}

// explain adds to why commands failed that these use compiled code, if they do. That can be the
// reason, as there is nothing in placeholders.
func explain(failure, checked error) error {
	var refused refusal
	if errors.As(checked, &refused) {
		return fmt.Errorf("%w\nThis can be because %s", failure, refused)
	}
	return errors.Join(failure, checked)
}

func readNames(file string) (map[string]bool, error) {
	var names []string
	if err := pyjson.ReadFile(file, &names); err != nil {
		return nil, err
	}
	result := map[string]bool{}
	for _, name := range names {
		result[pyjson.Decode(name)] = true
	}
	return result, nil
}

func (d *dryRun) execute() error {
	failure := d.runWithoutCompiling()
	d.Log("Ran commands")
	if d.root == "" {
		// It didn't get to the commands of this element.
		var err error
		if d.root, err = d.SourceRoot(); err != nil {
			return err
		}
	}
	if err := d.CollectMessages(map[string]string{"state/log": "configure-log", "state/failed_links": "failed_links"}); err != nil {
		return err
	}
	// Either is why commands fail, but don't need to.
	needsSources, err := d.reportNeededSources()
	if err != nil {
		return err
	}
	if needed, err := d.ReportNeeded(); needed || needsSources || err != nil {
		return err
	}
	d.Log("Read traces")
	if continued, err := d.checkContinued(); !continued || err != nil {
		return err
	}
	if converted, err := d.convertPrograms(); converted || err != nil {
		return err
	}
	err = d.checkCommands()
	var refused refusal
	if failure != nil {
		return explain(failure, err)
	}
	if errors.As(err, &refused) {
		return d.WriteFailure(&introspect.Failure{Tier: 1, Code: "compiled-code-used", Message: string(refused)})
	} else if err != nil {
		return err
	}
	if d.Options.Units && d.Options.Tests {
		return d.convertTests()
	} else if d.Options.Units {
		return d.convertToUnits()
	}
	if err := d.convertRecording(); err != nil {
		return err
	}
	if needsSources, err = d.reportNeededSources(); needsSources || err != nil {
		return err
	}
	if err := d.Collect(); err != nil {
		return err
	}
	if artifact.Exists(d.Output + "/failure.json") {
		return nil
	}
	return d.writeInterface()
}

func (d *dryRun) addKeptSources(root string) error {
	kept, err := configure.AddKept(d.Options.Kept, root, d.Output)
	for _, name := range kept {
		delete(d.narrowed, name)
		if d.kept == nil {
			d.kept = map[string]bool{}
		}
		d.kept[name] = true
	}
	return err
}

// runWithoutCompiling runs the commands and records what they do.
func (d *dryRun) runWithoutCompiling() error {
	if err := d.StageForCommands(); err != nil {
		return err
	}
	var err error
	if d.root, err = d.SourceRoot(); err != nil {
		return err
	}
	if d.Options.Configured != "" {
		copied, written, err := configure.Apply(d.Options.Configured, d.root)
		if err != nil {
			return err
		}
		d.copied = copied
		d.Log("Applied what configuring changed")
		maps.DeleteFunc(d.narrowed, func(name string, _ bool) bool { return written[name] })
		d.commands = d.commands[d.Options.Element.Configure:]
	}
	if err := errors.Join(d.skipFinished(), d.stageStandIns()); err != nil {
		return err
	}
	if d.Dependencies, err = introspect.FindDependencies(d.Build, d.Options); err != nil {
		return err
	}
	if err := os.Mkdir(d.recording(), 0o755); err != nil {
		return err
	}
	environment := introspect.WithLinkers(artifact.Environment(d.Element.Public))
	useProcessors(environment, runtime.NumCPU())
	if len(d.narrowed) > 0 || d.Options.Programs != nil {
		// Whatever asks for something fails. This has Make go on with all that doesn't depend
		// on that, which may ask for more.
		environment["MAKEFLAGS"] = strings.TrimSpace("-k " + environment["MAKEFLAGS"])
	}
	if d.Options.Units {
		// Cargo runs that in place of rustc.
		environment["RUSTC_WRAPPER"] = bstbuild.Tracked + "/ld/rustc-wrapper"
	}
	if err := d.stagePrograms(); err != nil {
		return err
	}
	if d.Options.Tests {
		d.commands = append(slices.Clone(d.commands), bstbuild.Tracked+"/ld/run-tests")
	}
	if err := d.watchProgress(); err != nil {
		return err
	}
	return d.Record(d.commands, environment, d.sibling("build-tracer"), d.recording(), d.runTraced)
}

var numberOfJobs = regexp.MustCompile(`(^|\s)-j\d+(\s|$)`)

// useProcessors has Make run as many jobs as there are processors. Elements specify how many
// to use for a build, but this hardly runs anything that needs much memory or time. Those
// that can't run more than one keep that.
func useProcessors(environment map[string]string, count int) {
	flags := environment["MAKEFLAGS"]
	if jobs := strings.TrimSpace(numberOfJobs.FindString(flags)); jobs != "" && jobs != "-j1" {
		environment["MAKEFLAGS"] = numberOfJobs.ReplaceAllString(flags, fmt.Sprintf("${1}-j%d${2}", count))
	}
}

func (d *dryRun) recording() string {
	return d.Directory + "/recording"
}

func (d *dryRun) sibling(name string) string {
	return path.Dir(d.Converter) + "/" + name
}

// stageStandIns has the stand-in take the place of all that compiles.
func (d *dryRun) stageStandIns() error {
	if err := errors.Join(
		os.Mkdir(d.Directory+"/ld", 0o755),
		os.MkdirAll(d.Directory+"/state/libraries", 0o755),
		files.Copy(d.Converter, d.Directory+"/stand-in"),
		os.WriteFile(d.Directory+"/root", []byte(d.Element.BuildRoot), 0o644),
		os.WriteFile(d.Directory+"/install_root", []byte(d.Element.InstallRoot), 0o644),
		os.WriteFile(d.Directory+"/narrowed", []byte(strings.Join(artifact.SortedKeys(d.narrowed), "\n")), 0o644),
		os.WriteFile(d.Directory+"/kept", []byte(strings.Join(artifact.SortedKeys(d.kept), "\n")), 0o644),
		os.WriteFile(d.Directory+"/libtool.sh", libtool, 0o644),
	); err != nil {
		return err
	}
	for _, name := range subprograms {
		if err := os.Symlink("../stand-in", d.Directory+"/ld/"+name); err != nil {
			return err
		}
	}
	if err := d.WrapLinkers(); err != nil {
		return err
	}
	if d.Options.Programs != nil {
		if err := d.stageInspectors(); err != nil {
			return err
		}
	}
	if d.Options.Units {
		// What these write is part of the result.
		return nil
	}
	output, err := exec.Command(d.Directory+"/stand-in", "--stand-in-tools").Output()
	if err != nil {
		return err
	}
	d.tools, err = d.replaceTools("/usr/bin", strings.Fields(string(output)))
	return err
}

// replaceTools has the stand-in take the place of programs, and returns which of these exist.
func (d *dryRun) replaceTools(directory string, tools []string) ([]string, error) {
	var result []string
	for _, name := range tools {
		full, err := d.Stage.Locate(directory + "/" + name)
		if err != nil {
			return nil, err
		}
		if !artifact.Exists(full) {
			continue
		}
		actual := full + ".actual"
		if err := os.Rename(full, actual); err != nil {
			return nil, err
		}
		// That could be a link to one of the others.
		if target, err := os.Readlink(actual); err == nil && slices.Contains(tools, path.Base(target)) {
			if err := errors.Join(os.Remove(actual), os.Symlink(target+".actual", actual)); err != nil {
				return nil, err
			}
		}
		if err := os.Symlink(bstbuild.Tracked+"/stand-in", full); err != nil {
			return nil, err
		}
		result = append(result, name)
	}
	return result, nil
}

// runTraced records what processes do as well. It is a [bstbuild.RunTraced].
func (d *dryRun) runTraced(_ *bstbuild.Build, command string, environment map[string]string, directory string, wrapper []string, trace string) error {
	index, err := strconv.Atoi(strings.TrimSuffix(trace, ".trace"))
	if err != nil {
		return err
	}
	if index == 0 {
		if err := d.restoreProgress(); err != nil {
			return err
		}
	}
	last := len(wrapper) - 1
	wrapper = slices.Concat(
		wrapper[:last], []string{"--out-processes", "/tmp/" + strings.TrimSuffix(trace, ".trace") + ".processes"}, readLists, createLibraries, wrapper[last:])
	if err := d.changeLibtool(libtoolSettings, libtoolSettings+libtoolLine); err != nil {
		return err
	}
	err = d.Run(command, environment, directory, wrapper)
	if err != nil && d.Options.Programs != nil {
		goesOn, otherErr := d.goesOn()
		if goesOn {
			d.Log("Going on after: %v", err)
			err = nil
		} else if d.progress != nil {
			d.progress.failed = index
		}
		err = errors.Join(err, otherErr)
	}
	read, readErr := d.ReadIntegrated(d.Temporary() + "/reads.json")
	maps.Copy(d.Needed, read)
	if err := errors.Join(err, readErr); err != nil {
		return err
	}
	return d.changeLibtool(libtoolLine, "")
}

// changeLibtool has scripts that Libtool generated use libtool.sh, or no longer do so.
func (d *dryRun) changeLibtool(former, replacement string) error {
	return files.Visit(d.root, func(name string, entry fs.DirEntry) error {
		if entry.Name() != "libtool" || !entry.Type().IsRegular() {
			return nil
		}
		return replaceInFile(d.root+"/"+name, former, replacement)
	})
}

// replaceInFile changes the contents of a file, but not its modification time, which
// Make looks at.
func replaceInFile(name, former, replacement string) error {
	data, err := os.ReadFile(name)
	if err != nil || !strings.Contains(string(data), former) {
		return err
	}
	info, err := os.Stat(name)
	if err != nil {
		return err
	}
	if err := os.WriteFile(name, []byte(strings.ReplaceAll(string(data), former, replacement)), 0o644); err != nil {
		return err
	}
	return os.Chtimes(name, info.ModTime(), info.ModTime())
}

func (d *dryRun) original(name string) string {
	if kept := d.Options.Kept + "/" + name; d.Options.Kept != "" && artifact.Exists(kept) {
		return kept
	}
	return d.Sources + "/tree/" + name
}

// programs returns the tools that rules run. That everything else works with interfaces
// is known by now.
func (d *dryRun) programs(rules []string) (map[string]bool, error) {
	words, result := map[string]bool{}, map[string]bool{}
	for _, rule := range rules {
		for _, word := range introspect.Words.FindAllString(rule, -1) {
			words[word] = true
		}
	}
	for _, tool := range d.tools {
		if !words[tool] {
			continue
		}
		result[tool] = true
		for _, other := range runs[tool] {
			result[other] = true
		}
	}
	return result, nil
}

// usesLibraries is for rules that run programs of the element, which need the
// libraries that these use.
func (d *dryRun) usesLibraries(text string) func(element string) bool {
	runsProgram := slices.ContainsFunc(programOfProject.FindAllStringSubmatch(text, -1), func(match []string) bool {
		return !strings.HasPrefix(match[1], "generate_")
	})
	used := map[string]bool{}
	if runsProgram {
		for _, match := range usedRepository.FindAllStringSubmatch(text, -1) {
			used[match[1]] = true
		}
	}
	return func(element string) bool { return used[d.Options.Repositories[element]] }
}
