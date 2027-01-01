// Package testrules turns programs that a build system runs as tests into rules for tests.
// What runs how comes from that build system: Meson, for example, writes it while it
// configures a project.
package testrules

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sstriker/buildstream-bazel/converter/ir"
	"github.com/sstriker/buildstream-bazel/internal/sliceutil"
)

// Test is a command that a build system runs as a test.
type Test struct {
	Name string
	// Program is the name of the target that the command runs.
	Program string
	Args    []string
	// Env has the variables that the command gets.
	Env map[string]string
	// Data has labels of what else it uses.
	Data    []string
	Timeout time.Duration
	Tags    []string
}

// Paths tells what the paths in arguments and variables refer to.
type Paths struct {
	// Source and Build are the same if the build doesn't have a directory of its own.
	Source, Build string
	// Outputs has labels of what targets create, by path in the build directory.
	Outputs map[string]string
}

// Add adds a rule for each test. If a program is just for a single test, it becomes one itself.
// Keep has the names of programs that need to remain besides those that rules or tests use.
func Add(pkg *ir.Package, tests []Test, paths Paths, keep map[string]bool) {
	byProgram := map[string][]Test{}
	for _, t := range tests {
		byProgram[t.Program] = append(byProgram[t.Program], t)
	}
	taken := map[string]bool{}
	for _, t := range pkg.Targets {
		taken[t.Name] = true
	}
	used := paths.used(pkg.Targets, tests)
	var result []ir.Target
	for _, target := range pkg.Targets {
		registered := byProgram[target.Name]
		if target.Kind != ir.KindCCBinary || len(registered) == 0 {
			result = append(result, target)
			continue
		}
		remains := keep[target.Name] || used[target.Name]
		if len(registered) == 1 && !remains {
			result = append(result, paths.rule(target, registered[0]))
			continue
		}
		code, program := split(target, Unused(target.Name+"_code", taken))
		result = append(result, code)
		if remains {
			result = append(result, program)
		}
		for _, t := range registered {
			test := program
			test.Name = RuleName(t.Name)
			if taken[test.Name] {
				test.Name += "_test"
			}
			test.Name = Unused(test.Name, taken)
			result = append(result, paths.rule(test, t))
		}
	}
	pkg.Targets = result
}

// used returns the names of targets that rules or tests refer to. This may have others too.
func (p Paths) used(targets []ir.Target, tests []Test) map[string]bool {
	var labels []string
	for _, t := range targets {
		labels = slices.Concat(labels, t.Srcs, t.Data, t.GenruleTools)
	}
	for _, t := range tests {
		labels = append(labels, t.Data...)
		for _, value := range append(values(t.Env), t.Args...) {
			p.replace(value, func(rel string, built bool) string {
				if built {
					labels = append(labels, p.Outputs[rel])
				}
				return ""
			})
		}
	}
	result := map[string]bool{}
	for _, label := range labels {
		result[label[strings.LastIndex(label, ":")+1:]] = true
	}
	return result
}

// split has a library compile what a program consists of, so that several can share it.
func split(target ir.Target, name string) (code, program ir.Target) {
	code = target
	code.Name, code.Kind = name, ir.KindCCLibrary
	code.LinkOpts, code.DynamicDeps, code.AdditionalLinkerInputs, code.Data = nil, nil, nil, nil
	code.ArtifactName = ""
	// The linker would leave out files that only have constructors otherwise.
	code.Linkstatic, code.Alwayslink = true, true
	code.Visibility = []string{"//visibility:private"}
	program = ir.Target{
		Name: target.Name, Kind: target.Kind, ArtifactName: target.ArtifactName,
		Deps:     []string{":" + name},
		LinkOpts: target.LinkOpts, DynamicDeps: target.DynamicDeps, AdditionalLinkerInputs: target.AdditionalLinkerInputs,
		Data: target.Data, Tags: target.Tags, Visibility: target.Visibility,
	}
	return code, program
}

func (p Paths) rule(target ir.Target, t Test) ir.Target {
	target.Kind = ir.KindCCTest
	target.ArtifactName = ""
	target.TestTimeout = t.Timeout
	target.Tags = sliceutil.SortedUnique(slices.Concat(target.Tags, t.Tags))
	target.Visibility = nil
	files := map[string]bool{}
	directories := map[string]bool{}
	for _, label := range t.Data {
		files[label] = true
	}
	for _, argument := range t.Args {
		// Bazel splits these the way that a shell does.
		target.TestArgs = append(target.TestArgs, quote(p.translate(argument, files, directories)))
	}
	for _, name := range sliceutil.SortedKeys(t.Env) {
		target.TestEnv = append(target.TestEnv, name+"="+p.translate(t.Env[name], files, directories))
	}
	for _, directory := range sliceutil.SortedKeys(directories) {
		if pattern := path.Join(directory, "**"); p.HasData(pattern) {
			target.TestDataGlobs = append(target.TestDataGlobs, pattern)
		}
	}
	for _, file := range sliceutil.SortedKeys(files) {
		// Bazel doesn't accept having the same file twice.
		if !slices.ContainsFunc(target.TestDataGlobs, func(pattern string) bool { return Matches(pattern, file) }) {
			target.TestData = append(target.TestData, file)
		}
	}
	return target
}

// Matches returns whether a pattern for files of a directory has one. That ends in ** if it has
// those of others below that too.
func Matches(pattern, file string) bool {
	directory, recursive := strings.CutSuffix(pattern, "**")
	rest, ok := strings.CutPrefix(file, strings.TrimSuffix(directory, "*"))
	return ok && isData(file) && !strings.HasPrefix(file, ":") && (recursive || !strings.Contains(rest, "/"))
}

// isData returns whether a pattern for the files of a directory has one.
func isData(file string) bool {
	return !strings.Contains(file, " ") && !slices.ContainsFunc(ir.TestDataExcludes, func(pattern string) bool {
		matched, _ := path.Match(path.Base(pattern), path.Base(file))
		return matched
	})
}

// HasData returns whether a pattern matches files that aren't code.
func (p Paths) HasData(pattern string) bool {
	found := false
	directory, recursive := strings.CutSuffix(pattern, "**")
	directory = filepath.Join(p.Source, strings.TrimSuffix(directory, "*"))
	_ = filepath.WalkDir(directory, func(name string, entry os.DirEntry, err error) error {
		switch {
		case err != nil:
		case entry.IsDir():
			if !recursive && name != directory {
				return filepath.SkipDir
			}
		case isData(filepath.ToSlash(name)):
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

// translate replaces absolute paths by ones that are valid while a test runs, and adds what is
// there to files and directories.
func (p Paths) translate(value string, files, directories map[string]bool) string {
	// Bazel expands variables.
	value = strings.ReplaceAll(value, "$", "$$")
	return p.replace(value, func(rel string, built bool) string {
		label := rel
		if built {
			label = p.Outputs[rel]
		}
		info, err := os.Stat(filepath.Join(p.Source, filepath.FromSlash(rel)))
		if built && label != "" || !built && err == nil && !info.IsDir() {
			files[label] = true
			return "$(rootpath " + label + ")"
		}
		if !built && err == nil {
			directories[rel] = true
		}
		return strings.TrimSuffix(ir.TestDirectory+"/"+rel, "/.")
	})
}

// partOfPath is what precedes a path if that is just the end of another one.
var partOfPath = regexp.MustCompile(`[\w.-]$`)

// replace calls a function for each path in a value that is below one of the directories. Those
// can be part of others, such as in --srcdir=/a or /a:/b. Relative ones are to the build
// directory, but only if that is what a target creates.
func (p Paths) replace(value string, replacement func(rel string, built bool) string) string {
	if p.Outputs[value] != "" {
		return replacement(value, true)
	}
	roots := []string{p.Build, p.Source}
	if p.Build == p.Source {
		// Only outputs tell which files are of the build.
		roots = roots[1:]
	}
	if len(p.Source) > len(p.Build) {
		slices.Reverse(roots)
	}
	for _, root := range roots {
		if root == "" {
			continue
		}
		pattern := regexp.MustCompile(regexp.QuoteMeta(root) + `(/[^:;,="'\s]*|$|[:;,="'\s])`)
		var result strings.Builder
		end := 0
		for _, m := range pattern.FindAllStringIndex(value, -1) {
			if option := strings.HasSuffix(value[:m[0]], "-I"); !option && partOfPath.MatchString(value[:m[0]]) {
				continue
			}
			rest := value[m[0]+len(root) : m[1]]
			if !strings.HasPrefix(rest, "/") {
				// This follows the path.
				m[1], rest = m[0]+len(root), ""
			}
			result.WriteString(value[end:m[0]])
			// Meson has ones like /build/../source/a.
			name := path.Join(root, rest)
			if rel, ok := below(name, root); ok {
				result.WriteString(replacement(rel, p.Outputs[rel] != "" || root == p.Build && root != p.Source))
			} else if rel, ok := below(name, p.Source); ok {
				result.WriteString(replacement(rel, false))
			} else {
				result.WriteString(name)
			}
			end = m[1]
		}
		value = result.String() + value[end:]
	}
	return value
}

// below returns what a path is relative to a directory that has it.
func below(name, directory string) (string, bool) {
	if name == directory {
		return ".", true
	}
	return strings.CutPrefix(name, directory+"/")
}

func values(m map[string]string) []string {
	var result []string
	for _, name := range sliceutil.SortedKeys(m) {
		result = append(result, m[name])
	}
	return result
}

var (
	expansion = regexp.MustCompile(`\$\(rootpath [^)]*\)|` + ir.TestDirectory)
	plain     = regexp.MustCompile(`^[\w./:=,+@%-]*$`)
)

func quote(value string) string {
	if value != "" && plain.MatchString(expansion.ReplaceAllString(value, "")) {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

var notInNames = regexp.MustCompile(`[^\w.+-]+`)

// RuleName returns a name for a rule that is like that of a test.
func RuleName(name string) string {
	return strings.Trim(notInNames.ReplaceAllString(name, "_"), "_.+-")
}

// Unused returns a name that isn't taken, and adds that to the others.
func Unused(name string, taken map[string]bool) string {
	candidate := name
	for i := 2; taken[candidate]; i++ {
		candidate = name + "_" + strconv.Itoa(i)
	}
	taken[candidate] = true
	return candidate
}
