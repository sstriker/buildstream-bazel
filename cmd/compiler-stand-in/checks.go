package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// isTest is whether the code that gets compiled is likely to be there to find
// out what the compiler or system supports, so that the outcome matters. That's
// what anything but a build tool does, unless a build tool runs that in turn. If
// the latter hides errors, it expects these as well.
func isTest(source string) bool {
	if name := filepath.Base(source); strings.HasPrefix(name, "conftest") || strings.HasPrefix(name, "_configtest") {
		return true
	}
	tool, libtool := buildTool(ancestors())
	if !tool {
		return true
	}
	// Libtool hides the errors of all but the first compilation of a file.
	errors, _ := os.Readlink("/proc/self/fd/2")
	return errors == "/dev/null" && !libtool
}

// buildTool returns whether a build tool is what causes a process to run, given
// the arguments of its ancestors, and whether that uses Libtool to do so.
func buildTool(ancestors [][]string) (tool, libtool bool) {
	for i, args := range ancestors {
		for j, a := range args {
			if j > 0 && strings.HasPrefix(a, "-") {
				continue
			}
			name := filepath.Base(a)
			switch {
			case j == 0 && isBuildTool(name):
				return !configuresCMake(ancestors[i+1:]), libtool
			case name == "setup.py" || name == "_in_process.py":
				// Python packages, by way of a hook unless they are old.
				return true, libtool
			case j > 2:
			case name == "configure" || name == "config.status":
				return false, libtool
			case name == "libtool" || strings.HasSuffix(name, "-libtool"):
				libtool = true
			}
		}
	}
	return false, libtool
}

func isBuildTool(name string) bool {
	return name == "make" || name == "gmake" || name == "ninja" || name == "samu"
}

// configuresCMake is whether CMake runs a build tool in order to check something, given the
// arguments of the ancestors of that. It also does so to build a project.
func configuresCMake(ancestors [][]string) bool {
	for _, args := range ancestors {
		switch name := filepath.Base(args[0]); {
		case name == "cmake":
			return !slices.Contains(args, "--build") && !slices.Contains(args, "-P")
		case !isBuildTool(name) && !strings.HasSuffix(name, "sh"):
			return false
		}
	}
	return false
}

// ancestors returns the arguments of the processes that this one is a descendant
// of, starting with its parent.
func ancestors() [][]string {
	var result [][]string
	for pid := os.Getppid(); pid > 1; {
		if data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)); err == nil {
			result = append(result, strings.Split(string(bytes.TrimRight(data, "\x00")), "\x00"))
		}
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			break
		}
		// The name of the program may have parentheses and spaces itself.
		var state string
		if _, err := fmt.Sscan(string(stat[bytes.LastIndexByte(stat, ')')+1:]), &state, &pid); err != nil {
			break
		}
	}
	return result
}
