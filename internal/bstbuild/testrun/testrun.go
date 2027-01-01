// Package testrun has what a dry run of the tests of a project tells. Its placeholders don't
// run in that case, but write how something runs these.
package testrun

import (
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Variable is there for placeholders if tests run. It has the path of the state of the
// stand-in for the compiler.
const Variable = "COMPILER_STAND_IN_TESTS"

const (
	// BaselineFile has a Baseline, and RunsFile a Run on each line.
	BaselineFile = "tests_baseline"
	RunsFile     = "tests"
	// CommandsFile has a Command on each line.
	CommandsFile = "test_commands"
)

// Command runs all tests of a project.
type Command struct {
	Directory string   `json:"directory"`
	Arguments []string `json:"arguments"`
}

// Baseline is what holds for all tests.
type Baseline struct {
	Environment []string `json:"environment"`
	// Output identifies where the output of tests goes, unless something reads it.
	Output string `json:"output"`
	// Started is in nanoseconds since 1970.
	Started int64 `json:"started"`
}

// Run is how something runs a program of the project.
type Run struct {
	// Process is the number of the process.
	Process   int      `json:"pid"`
	Program   string   `json:"program"`
	Args      []string `json:"args"`
	Directory string   `json:"directory"`
	// Environment has the variables that differ from those of the build.
	Environment map[string]string `json:"environment"`
	// Name is that of the test, if that isn't the name of the program.
	Name string `json:"name,omitempty"`
	// OnlyTest is whether the program got linked in order to run the tests.
	OnlyTest bool `json:"only_test"`
	// Unsupported is why cc_test() can't do the same.
	Unsupported string `json:"unsupported,omitempty"`
}

// Make is a command that runs that.
type Make struct {
	Directory string
	// Args are without targets, and have the name of the program first.
	Args []string
}

var (
	executed = regexp.MustCompile(`(?m)^(?:cwd:"([^"]*)" +)?execve\("[^"]*", \[(.*)\]`)
	argument = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"`)
	assigns  = regexp.MustCompile(`^\w+[+:?]?=`)

	// withValue are options of Make that another argument can follow.
	withValue = []string{"-C", "-E", "-I", "-W", "-f", "-o"}
)

// Makes returns the commands of a trace that run Make, other than those that it runs itself in
// a subdirectory. If several do so in the same directory, that is the first one.
func Makes(trace string) []Make {
	var result []Make
	for _, line := range executed.FindAllStringSubmatch(trace, -1) {
		var args []string
		for _, match := range argument.FindAllStringSubmatch(line[2], -1) {
			args = append(args, strings.NewReplacer(`\"`, `"`, `\\`, `\`, `\n`, "\n", `\t`, "\t").Replace(match[1]))
		}
		if len(args) == 0 || path.Base(args[0]) != "make" && path.Base(args[0]) != "gmake" {
			continue
		}
		m, ok := parseMake(line[1], args)
		if ok && !slices.ContainsFunc(result, func(other Make) bool { return isBelow(m.Directory, other.Directory) }) {
			result = append(result, m)
		}
	}
	return result
}

func isBelow(name, directory string) bool {
	rel, err := filepath.Rel(directory, name)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

// parseMake returns false for what configure scripts use to check something.
func parseMake(directory string, args []string) (Make, bool) {
	m := Make{Directory: directory, Args: args[:1:1]}
	for i := 1; i < len(args); i++ {
		a := args[i]
		if a == "" || a[0] != '-' {
			if assigns.MatchString(a) && !strings.HasPrefix(a, "DESTDIR=") {
				m.Args = append(m.Args, a)
			}
			continue
		}
		option, value := a, ""
		if slices.Contains(withValue, a) && i+1 < len(args) {
			i++
			value = args[i]
		} else if len(a) > 2 && slices.Contains(withValue, a[:2]) {
			option, value = a[:2], a[2:]
		}
		switch {
		case option == "-C":
			m.Directory = join(m.Directory, value)
			continue
		case option == "-f" && strings.HasPrefix(path.Base(value), "conf"):
			return m, false
		case option == "-n" || option == "-q" || option == "-p" || option == "--version" || option == "-v":
			return m, false
		}
		m.Args = append(m.Args, option)
		if value != "" {
			m.Args = append(m.Args, value)
		}
	}
	return m, path.IsAbs(m.Directory)
}

func join(directory, name string) string {
	if path.IsAbs(name) {
		return path.Clean(name)
	}
	return path.Join(directory, name)
}
