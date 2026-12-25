package main

import (
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// maximumResponseFileSize is far more than any linker command needs.
const maximumResponseFileSize = 64 << 20

// expandResponseFiles replaces arguments of compilers, linkers and archivers of
// the form @file by the arguments that the file contains. Build systems tend to
// remove these files right after using them, so this can't be done afterwards.
func expandResponseFiles(cwd string, argv []string) []string {
	if len(argv) < 2 || !takesResponseFiles(filepath.Base(argv[0])) {
		return argv
	}
	return append(argv[:1:1], expandArguments(cwd, argv[1:], 0)...)
}

func takesResponseFiles(program string) bool {
	for _, name := range []string{"ar", "cc", "c++", "g++", "gcc", "clang", "clang++", "ld"} {
		if program == name || strings.HasSuffix(program, "-"+name) || strings.HasPrefix(program, name+"-") {
			return true
		}
	}
	return false
}

func expandArguments(cwd string, argv []string, depth int) []string {
	var result []string
	for _, a := range argv {
		name, ok := strings.CutPrefix(a, "@")
		// These may refer to each other.
		if !ok || name == "" || depth > 10 {
			result = append(result, a)
			continue
		}
		if !filepath.IsAbs(name) {
			name = filepath.Join(cwd, name)
		}
		info, err := os.Stat(name)
		if err != nil || !info.Mode().IsRegular() || info.Size() > maximumResponseFileSize {
			result = append(result, a)
			continue
		}
		body, err := os.ReadFile(name)
		if err != nil {
			result = append(result, a)
			continue
		}
		result = append(result, expandArguments(cwd, splitResponseFile(string(body)), depth+1)...)
	}
	return result
}

// splitResponseFile does what buildargv() of libiberty does: arguments are
// separated by whitespace, and may contain quotes and backslashes.
func splitResponseFile(body string) []string {
	var result []string
	var current strings.Builder
	inArgument, escaped := false, false
	var quote rune
	for _, c := range body {
		switch {
		case escaped:
			current.WriteRune(c)
			escaped = false
		case c == '\\':
			inArgument, escaped = true, true
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				current.WriteRune(c)
			}
		case c == '\'' || c == '"':
			inArgument, quote = true, c
		case unicode.IsSpace(c):
			if inArgument {
				result = append(result, current.String())
				current.Reset()
				inArgument = false
			}
		default:
			inArgument = true
			current.WriteRune(c)
		}
	}
	if inArgument {
		result = append(result, current.String())
	}
	return result
}
