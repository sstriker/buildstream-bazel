// Package buildfile adjusts the BUILD files that converters write.
//
// These have a fixed format, so most of this goes by lines instead of parsing them. That
// keeps the comments and layout as these are.
package buildfile

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Name is that of the files that converters write.
const Name = "BUILD.bazel"

// foreign are files that would conflict with the output of a converter, for projects that
// have their own support for Bazel.
var foreign = map[string]bool{
	"BUILD": true, "BUILD.bazel": true, "WORKSPACE": true, "WORKSPACE.bazel": true, "MODULE.bazel": true,
	"MODULE.bazel.lock": true, "REPO.bazel": true, ".bazelignore": true, ".bazelrc": true, ".bazelversion": true,
}

// DeleteForeign deletes what a project has for Bazel.
func DeleteForeign(root string) error {
	return filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || !foreign[entry.Name()] || entry.IsDir() {
			return err
		}
		if info, err := os.Stat(name); err == nil && info.IsDir() {
			return nil
		}
		return os.Remove(name)
	})
}

// Directories returns those that have a BUILD file, in order.
func Directories(root string) ([]string, error) {
	var result []string
	err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Name() == Name && !entry.IsDir() {
			result = append(result, filepath.Dir(name))
		}
		return err
	})
	return result, err
}

// Lines are those of a BUILD file, with the newlines. Edits can make an element consist of
// several lines, or none. So the numbers remain valid.
type Lines []string

// Read reads a BUILD file.
func Read(name string) (Lines, error) {
	data, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	lines := strings.SplitAfter(string(data), "\n")
	if last := len(lines) - 1; lines[last] == "" {
		lines = lines[:last]
	}
	return lines, nil
}

// Write writes a BUILD file.
func (l Lines) Write(name string) error {
	return os.WriteFile(name, []byte(strings.Join(l, "")), 0o644)
}

// BasicCommands are what the shell of a worker provides, if only to run genrule-setup.sh.
var BasicCommands = map[string]bool{
	"bash": true, "cat": true, "chmod": true, "cp": true, "echo": true, "env": true, "false": true, "ln": true,
	"mkdir": true, "mktemp": true, "mv": true, "printf": true, "rm": true, "sed": true, "sh": true, "test": true,
	"touch": true, "true": true,
}

// AddTo extends an attribute that has a list of strings, or adds it. The rule is from the
// line begin until end, which is the one with the closing parenthesis.
func (l Lines) AddTo(begin, end int, attribute string, labels ...string) {
	var entries strings.Builder
	for _, label := range labels {
		fmt.Fprintf(&entries, "        \"%s\",\n", label)
	}
	single := regexp.MustCompile(`\A    ` + attribute + ` = \[(.+)\],(  #.*)?\n\z`)
	l.extend(begin, end, attribute, single, "[", "]", entries.String())
}

// SetVariable adds an entry to an attribute that has a dictionary, or adds that.
func (l Lines) SetVariable(begin, end int, attribute, name, value string) {
	single := regexp.MustCompile(`\A    ` + attribute + ` = \{(.+)\},()\n\z`)
	l.extend(begin, end, attribute, single, "{", "}", fmt.Sprintf("        \"%s\": \"%s\",\n", name, value))
}

func (l Lines) extend(begin, end int, attribute string, single *regexp.Regexp, opening, closing, entries string) {
	first := "    " + attribute + " = " + opening + "\n"
	for i := begin; i < end; i++ {
		if match := single.FindStringSubmatch(l[i]); match != nil {
			l[i] = first + "        " + match[1] + ",\n" + entries + "    " + closing + "," + match[2] + "\n"
			return
		}
		// An earlier call may have added the attribute to the end of another line.
		if at := strings.Index("\n"+l[i], "\n"+first); at >= 0 {
			at += len(first)
			l[i] = l[i][:at] + entries + l[i][at:]
			return
		}
	}
	l[end-1] += first + entries + "    " + closing + ",\n"
}

// End returns the line with the closing parenthesis of the rule that has a line.
func (l Lines) End(line int) (int, error) {
	if i := slices.IndexFunc(l[line:], func(s string) bool { return strings.HasPrefix(s, ")") }); i >= 0 {
		return line + i, nil
	}
	return 0, fmt.Errorf("there is no end of the rule with %q", l[line])
}

var ruleStart = regexp.MustCompile(`\A\w+\(\n`)

// Rules calls a function for each rule, with the numbers of its first and last lines.
func (l Lines) Rules(visit func(begin, end int) error) error {
	begin := 0
	for i := range l {
		if ruleStart.MatchString(l[i]) {
			begin = i
		} else if strings.HasPrefix(l[i], ")") {
			if err := visit(begin, i); err != nil {
				return err
			}
		}
	}
	return nil
}
