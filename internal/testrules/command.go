package testrules

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sstriker/buildstream-bazel/converter/ir"
	"github.com/sstriker/buildstream-bazel/internal/sliceutil"
)

// CommandTest is what command_test() has. That is for what cc_test() can't express, such as
// scripts. See rules_buildstream_bazel/rules/command_test.bzl.
type CommandTest struct {
	// Command is for a shell, and Directory where that runs, relative to the package.
	Command, Directory string
	Env                map[string]string
	// Programs maps labels to the paths that the command finds these at.
	Programs map[string]string
	// Data has files, and Globs patterns for these.
	Data, Globs []string
	// Root is the path that the command has for the directory of the package.
	Root string
	// ExitOnError is whether the first command that fails ends the shell.
	ExitOnError bool
	// Skippable is whether status 77 is for a test that got skipped, and 99 for an error.
	Skippable bool
	MustFail  bool
	Timeout   time.Duration
	Tags      []string
}

// Target returns the rule.
func (c CommandTest) Target(name string) ir.Target {
	attributes := []ir.NativeAttr{{Name: "command", Str: c.Command}}
	add := func(a ir.NativeAttr, set bool) {
		if set {
			attributes = append(attributes, a)
		}
	}
	data := ir.NativeAttr{Name: "data", List: slices.DeleteFunc(sliceutil.SortedUnique(c.Data), func(name string) bool {
		return slices.ContainsFunc(c.Globs, func(pattern string) bool { return Matches(pattern, name) })
	})}
	if len(c.Globs) > 0 {
		data.Glob = &ir.NativeGlob{Include: c.Globs, Exclude: ir.TestDataExcludes}
	}
	if len(data.List) == 0 {
		data.List = nil
	}
	yes := func(name string) ir.NativeAttr { return ir.NativeAttr{Name: name, Ident: "True"} }
	add(data, data.List != nil || data.Glob != nil)
	add(ir.NativeAttr{Name: "directory", Str: c.Directory}, c.Directory != "" && c.Directory != ".")
	add(ir.NativeAttr{Name: "env", Dict: c.Env}, len(c.Env) > 0)
	add(yes("exit_on_error"), c.ExitOnError)
	add(yes("must_fail"), c.MustFail)
	add(ir.NativeAttr{Name: "programs", Dict: c.Programs}, len(c.Programs) > 0)
	add(ir.NativeAttr{Name: "root", Str: c.Root}, c.Root != "")
	add(yes("skippable"), c.Skippable)
	add(ir.NativeAttr{Name: "tags", List: sliceutil.SortedUnique(c.Tags)}, len(c.Tags) > 0)
	return ir.Target{Name: name, Kind: ir.KindNativeRule, TestTimeout: c.Timeout, NativeRule: &ir.NativeRuleSpec{
		Kind: "command_test", LoadFrom: "@rules_buildstream_bazel//rules:command_test.bzl", Attrs: attributes,
	}}
}

// Command is a command that a build system runs as a test, other than one of its programs as
// such.
type Command struct {
	Name      string
	Arguments []string
	// Directory is where it runs, if that isn't the build directory.
	Directory string
	Env       map[string]string
	// Data has labels of what else it uses.
	Data     []string
	MustFail bool
	Timeout  time.Duration
	Tags     []string
}

// commandRoot stands for the directory that a command finds its files in.
const commandRoot = "@TREE@"

// AddCommands adds a rule for each command, and the programs that these use to the ones to keep.
// It needs to come before Add, which replaces programs that aren't.
func AddCommands(pkg *ir.Package, commands []Command, paths Paths, keep map[string]bool) []ir.Target {
	taken := map[string]bool{}
	for _, t := range pkg.Targets {
		taken[t.Name] = true
	}
	var result []ir.Target
	for _, c := range commands {
		test := paths.commandTest(c)
		for label := range test.Programs {
			if name, ok := strings.CutPrefix(label, ":"); ok {
				keep[name] = true
			}
		}
		name := RuleName(c.Name)
		if taken[name] {
			name += "_test"
		}
		result = append(result, test.Target(Unused(name, taken)))
	}
	return result
}

func (p Paths) commandTest(c Command) CommandTest {
	test := CommandTest{Env: map[string]string{}, Programs: map[string]string{}, Skippable: true, MustFail: c.MustFail, Timeout: c.Timeout, Tags: c.Tags}
	build := "build"
	if rel, ok := below(p.Build, p.Source); ok {
		build = rel
	}
	directories := map[string]bool{}
	translate := func(value string) string {
		return p.replace(value, func(rel string, built bool) string {
			if built {
				if label := p.Outputs[rel]; label != "" {
					test.Programs[label] = path.Join(build, rel)
				}
				return path.Join(commandRoot, build, rel)
			}
			if info, err := os.Stat(filepath.Join(p.Source, filepath.FromSlash(rel))); err == nil && info.IsDir() {
				directories[rel] = true
			} else if err == nil {
				test.Data = append(test.Data, rel)
			}
			return path.Join(commandRoot, rel)
		})
	}
	arguments := make([]string, 0, len(c.Arguments))
	for _, a := range c.Arguments {
		arguments = append(arguments, shellQuote(translate(a)))
	}
	test.Command = strings.Join(arguments, " ")
	for name, value := range c.Env {
		test.Env[name] = translate(value)
	}
	// Scripts tend to use files that are next to them.
	for _, name := range test.Data {
		directories[path.Dir(name)] = true
	}
	directory := c.Directory
	if directory == "" {
		directory = p.Build
	}
	test.Directory = strings.TrimPrefix(strings.TrimPrefix(translate(directory), commandRoot), "/")
	for _, label := range c.Data {
		for _, output := range sliceutil.SortedKeys(p.Outputs) {
			if p.Outputs[output] == label {
				test.Programs[label] = path.Join(build, output)
			}
		}
	}
	test.Globs = p.Patterns(sliceutil.SortedKeys(directories))
	if strings.Contains(test.Command+strings.Join(values(test.Env), " "), commandRoot) {
		test.Root = commandRoot
	}
	return test
}

// Patterns returns ones for the files of directories, for as far as they have any. Of the
// directory of the package, this only has the files that are in there directly.
func (p Paths) Patterns(directories []string) []string {
	var result []string
	for _, directory := range sliceutil.SortedUnique(directories) {
		pattern := "*"
		if directory != "." && directory != "" {
			pattern = directory + "/**"
		}
		if p.HasData(pattern) && !slices.ContainsFunc(result, func(other string) bool { return Matches(other, pattern) }) {
			result = append(result, pattern)
		}
	}
	return result
}

// shellQuote quotes an argument if a shell would change it.
func shellQuote(value string) string {
	if value != "" && plain.MatchString(value) {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}
