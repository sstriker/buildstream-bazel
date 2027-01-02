// Command assemble-artifact creates the artifact of an element from its interface and what
// the targets of its conversion build, as actions.
//
//	assemble-artifact strip <strip> <input> <output>
//	assemble-artifact assemble <interface> <files.json> <output>
//	assemble-artifact describe <installed.json> <interface>
//
// The first is for a single program or library. It removes symbols, like builds do before
// they install a file, and the directories in which Bazel has programs look for libraries.
//
// The second replaces placeholders, given the paths of files by where they get installed.
// Without any that are left, the output isn't an interface. Debug information isn't there.
// It compresses files if their path has the suffix .gz, and nothing did so before.
//
// The third creates the interface of an element that has BUILD files of its own, given an
// [authored.Installed].
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/assemble"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/authored"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/binaries"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/program"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// isOfBazel returns whether programs only look for libraries in a directory in order to
// run without being installed.
func isOfBazel(directory string) bool {
	return strings.HasPrefix(directory, "$ORIGIN/") && (strings.Contains(directory, "/_solib_") || strings.Contains(directory, ".runfiles/"))
}

func strip(tool, input, output string) error {
	if err := files.CopyContents(input, output); err != nil {
		return err
	}
	// Rules that run a script may have created it.
	if compiled, err := binaries.IsCompiled(output); err != nil || !compiled {
		return err
	}
	if err := os.Chmod(output, 0o755); err != nil {
		return err
	}
	option := "--strip-unneeded"
	if strings.HasSuffix(output, ".a") {
		option = "--strip-debug"
	}
	command := exec.Command(tool, option, "--remove-section=.comment", "--remove-section=.note", "--enable-deterministic-archives", output)
	command.Stderr = os.Stderr
	if err := command.Run(); err != nil {
		return fmt.Errorf("%s: %w", tool, err)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		return err
	}
	if binaries.KeepSearched(data, func(directory string) bool { return !isOfBazel(directory) }) {
		if err := os.WriteFile(output, data, 0o755); err != nil {
			return err
		}
	}
	mode := os.FileMode(0o644)
	if !strings.HasSuffix(output, ".a") {
		mode = 0o755
	}
	return os.Chmod(output, mode)
}

func fromList(interfacePath, list, output string) error {
	var built map[string]string
	if err := pyjson.ReadFile(list, &built); err != nil {
		return err
	}
	return assemble.Assemble(interfacePath, built, output)
}

func describe(list, output string) error {
	var installed authored.Installed
	if err := pyjson.ReadFile(list, &installed); err != nil {
		return err
	}
	return authored.Describe(&installed, output)
}

func main() {
	program.Main(func(_ *os.File) error {
		switch arguments := os.Args[1:]; {
		case len(arguments) == 4 && arguments[0] == "strip":
			return strip(arguments[1], arguments[2], arguments[3])
		case len(arguments) == 4 && arguments[0] == "assemble":
			return fromList(arguments[1], arguments[2], arguments[3])
		case len(arguments) == 3 && arguments[0] == "describe":
			return describe(arguments[1], arguments[2])
		}
		return errors.New("usage: assemble-artifact strip <strip> <input> <output> | assemble <interface> <files.json> <output> | describe <installed.json> <interface>")
	})
}
