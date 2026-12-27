package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Options of `meson setup` that take a value as a separate argument.
var mesonValueOptions = []string{
	"--auto-features", "--backend", "--bindir", "--buildtype", "--cmake-prefix-path", "--cross-file", "--datadir",
	"--default-both-libraries", "--default-library", "--force-fallback-for", "--includedir", "--infodir",
	"--install-umask", "--layout", "--libdir", "--libexecdir", "--licensedir", "--localedir", "--localstatedir",
	"--mandir", "--native-file", "--optimization", "--pkg-config-path", "--prefix", "--sbindir", "--sharedstatedir",
	"--sysconfdir", "--unity", "--unity-size", "--warnlevel", "--wrap-mode", "-D",
}

// applyMesonCommand sets the options that correspond to the arguments of a
// `meson setup` command, relative to a directory. This lets the converter stand
// in for meson in existing build instructions. The build directory gets ignored.
func applyMesonCommand(a *args, arguments []string, directory string) error {
	i := slices.Index(arguments, "setup")
	if i < 0 {
		return fmt.Errorf("only meson setup is supported")
	}
	var positional []string
	for i++; i < len(arguments); i++ {
		arg := arguments[i]
		switch {
		case !strings.HasPrefix(arg, "-"):
			positional = append(positional, arg)
		case arg == "--reconfigure" || arg == "--wipe" || arg == "--fatal-meson-warnings":
		default:
			a.mesonExtraArgs = append(a.mesonExtraArgs, arg)
			if slices.Contains(mesonValueOptions, arg) {
				if i++; i == len(arguments) {
					return fmt.Errorf("meson %s lacks a value", arg)
				}
				a.mesonExtraArgs = append(a.mesonExtraArgs, arguments[i])
			}
		}
	}
	if len(positional) > 2 {
		return fmt.Errorf("meson setup has too many arguments: %q", positional)
	}
	if a.sourceRoot != "" {
		return nil
	}
	// Either may come first. Only the one with the sources has this file.
	for _, dir := range append(positional, ".") {
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(directory, dir)
		}
		if _, err := os.Stat(filepath.Join(dir, "meson.build")); err == nil {
			a.sourceRoot = filepath.Clean(dir)
			return nil
		}
	}
	return fmt.Errorf("no meson.build found")
}
