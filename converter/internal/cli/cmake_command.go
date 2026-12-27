package cli

import (
	"fmt"
	"path/filepath"
	"strings"
)

// applyCMakeCommand sets the options that correspond to the arguments of a
// cmake command that configures a project, relative to a directory. This lets
// the converter stand in for cmake in existing build instructions.
func applyCMakeCommand(a *Args, arguments []string, directory string) error {
	source := ""
	for i := 0; i < len(arguments); i++ {
		arg := arguments[i]
		if !strings.HasPrefix(arg, "-") {
			source = arg
			continue
		}
		if len(arg) < 2 || !strings.Contains("ABCDGHSTUW", arg[1:2]) {
			// Options such as --fresh and --log-level=<level>.
			switch {
			case arg == "--toolchain" || arg == "--install-prefix" || strings.HasPrefix(arg, "--preset"):
				return fmt.Errorf("cmake %s is not supported", arg)
			}
			continue
		}
		name, value := arg[:2], arg[2:]
		if value == "" && name != "-W" {
			if i++; i == len(arguments) {
				return fmt.Errorf("cmake %s lacks a value", name)
			}
			value = arguments[i]
		}
		switch name {
		case "-C", "-T", "-U":
			return fmt.Errorf("cmake %s is not supported", name)
		case "-D":
			key, setting, _ := strings.Cut(value, "=")
			if key, _, _ := strings.Cut(key, ":"); key == "CMAKE_BUILD_TYPE" {
				a.BuildType = setting
				continue
			}
			a.CmakeDefines = append(a.CmakeDefines, value)
		case "-H", "-S":
			source = value
		}
	}
	if a.SourceRoot == "" {
		if !filepath.IsAbs(source) {
			source = filepath.Join(directory, source)
		}
		a.SourceRoot = filepath.Clean(source)
	}
	return nil
}
