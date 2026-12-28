package main

import (
	"bytes"
	"path"
	"regexp"
	"slices"
	"strings"
)

// The converters ask the build system what it would run. That doesn't depend on
// the code in source files, so an edit of one needn't repeat a conversion: see
// "Edit scenarios" in docs/architecture.md. bonanza/freedesktop_sdk/narrow.py
// does the same for elements, so a fix of these expressions may apply to both.
var (
	codeFile = regexp.MustCompile(`\.(?:c|cc|cpp|cxx|c\+\+|C|m|mm|s|S|asm)$`)
	// include has the lines that remain, as converters use these to declare headers.
	include = regexp.MustCompile(`(?m)^[ \t]*[#%][ \t]*(?:include|include_next|import)\b.*$|^[ \t]*#[ \t]*define[ \t]+\w+[ \t]*(?:"[^"\n]+"|<[^>\n]+>).*$`)

	buildFile = regexp.MustCompile(`^(?:CMakeLists\.txt|.*\.cmake|.*\.py)$`)
	// check has calls that compile, run or read a file while configuring.
	check = regexp.MustCompile(`(?i)\b(?:compiles|links|run|preprocess|try_compile|try_run|check_\w+|file|configure_file|run_command|read|hash|execute_process|open)\s*\(`)
	// codeName includes names that consist of variables, such as check_${name}.c.
	codeName = regexp.MustCompile(`(?:[\w.+-]|\$\{\w+\}|@\w+@)+\.(?:c|cc|cpp|cxx|C|m|mm|s|S|asm)\b`)
	variable = regexp.MustCompile(`\$\{\w+\}|@\w+@`)
	// readVariable reads a file of which only a variable has the name. It can be
	// any of those that the build file mentions.
	readVariable = regexp.MustCompile(`(?i)(?:configure_file\s*\(|file\s*\(\s*(?:READ|STRINGS|COPY)\b)\s*"?[^\s")]*\$\{\w+\}"?\s`)

	mayUseGit = regexp.MustCompile(`\.(?:sh|pl|in)$`)
	usesGit   = regexp.MustCompile(`(?i)(?:^|[^a-z0-9@.])git(?:$|[^a-z0-9@.:/])|vcs_tag|(?:^|[^\w-])\.git\b`)
)

// Directories with modules of CMake, which can have code to compile as a check.
var moduleDirectories = []string{"cmake", "CMake", "cmake_modules"}

// callArguments returns the arguments of a call, given what is after its parenthesis.
func callArguments(text string) string {
	depth := 1
	for i, c := range text {
		switch c {
		case '(':
			depth++
		case ')':
			depth--
		}
		if depth == 0 {
			return text[:i]
		}
	}
	return text
}

// usedWhileConfiguring returns an expression for the names of sources whose
// content the build system uses by itself. Projects compile some to find out
// what the system supports.
func usedWhileConfiguring(texts []string) *regexp.Regexp {
	names := []string{}
	for _, text := range texts {
		used := []string{text}
		if !readVariable.MatchString(text) {
			used = nil
			for _, position := range check.FindAllStringIndex(text, -1) {
				used = append(used, callArguments(text[position[1]:]))
			}
		}
		for _, u := range used {
			for _, name := range codeName.FindAllString(u, -1) {
				var parts []string
				for _, part := range variable.Split(name, -1) {
					parts = append(parts, regexp.QuoteMeta(part))
				}
				names = append(names, strings.Join(parts, ".*"))
			}
		}
	}
	if len(names) == 0 {
		return nil
	}
	slices.Sort(names)
	return regexp.MustCompile("^(?:" + strings.Join(slices.Compact(names), "|") + ")$")
}

// narrow removes what conversions don't depend on.
func narrow(t tree) error {
	var texts []string
	git := false
	for p, n := range t {
		if n.kind != regular || inDirectory(p, ".git") {
			continue
		}
		name := path.Base(p)
		isBuildFile := buildFile.MatchString(name)
		if !isBuildFile && !mayUseGit.MatchString(name) && n.mode&0o111 == 0 {
			continue
		}
		data, err := n.content.read()
		if err != nil {
			return err
		}
		if isBuildFile {
			texts = append(texts, string(data))
		}
		git = git || usesGit.Match(data)
	}
	keep := usedWhileConfiguring(texts)
	for p, n := range t {
		name := path.Base(p)
		if inDirectory(p, ".git") {
			if !git {
				delete(t, p)
			}
			continue
		}
		if n.kind != regular || !codeFile.MatchString(name) || keep != nil && keep.MatchString(name) ||
			slices.ContainsFunc(moduleDirectories, func(d string) bool { return inDirectory(parentOf(p), d) }) {
			continue
		}
		data, err := n.content.read()
		if err != nil {
			return err
		}
		var lines [][]byte
		for _, line := range include.FindAll(data, -1) {
			lines = append(lines, line, []byte("\n"))
		}
		t[p] = &node{kind: regular, mode: n.mode, owner: n.owner, content: content{data: bytes.Join(lines, nil)}}
	}
	return nil
}

// inDirectory returns whether a path has a part with a name.
func inDirectory(p, name string) bool { return slices.Contains(strings.Split(p, "/"), name) }
