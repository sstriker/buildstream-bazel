// Command assemble-artifact creates the artifact of an element from its interface and what
// the targets of its conversion build, as actions.
//
//	assemble-artifact strip <strip> <input> <output>
//	assemble-artifact assemble <interface> <files.json> <output>
//
// The first is for a single program or library. It removes symbols, like builds do before
// they install a file, and the directories in which Bazel has programs look for libraries.
//
// The second replaces placeholders, given the paths of files by where they get installed.
// Without any that are left, the output isn't an interface. Debug information isn't there.
// It compresses files if their path has the suffix .gz, and nothing did so before.
package main

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/binaries"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/program"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

const debugDirectory = "usr/lib/debug"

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

func isDebug(name string) bool {
	return name == debugDirectory || strings.HasPrefix(name, debugDirectory+"/")
}

func assemble(interfacePath, list, output string) error {
	var built map[string]string
	if err := pyjson.ReadFile(list, &built); err != nil {
		return err
	}
	a, err := artifact.Load(interfacePath)
	if err != nil {
		return err
	}
	if a.Interface == nil {
		return fmt.Errorf("%s is not an interface", interfacePath)
	}
	names, err := a.Files()
	if err != nil {
		return err
	}
	for _, name := range names {
		if isDebug(name) {
			continue
		}
		source, isBuilt := built[name]
		if !isBuilt {
			if a.Interface.Placeholders[name] != "" {
				return fmt.Errorf("nothing builds %s", name)
			}
			source = a.Path + "/files/" + name
		}
		if err := copyFile(source, a.Path+"/files/"+name, output+"/files/"+name); err != nil {
			return err
		}
	}
	directories := slices.DeleteFunc(append([]string(nil), a.Directories...), isDebug)
	links := map[string]string{}
	for name, target := range a.Links {
		if !isDebug(name) {
			links[name] = target
		}
	}
	return errors.Join(
		os.MkdirAll(output+"/files", 0o755),
		pyjson.WriteFile(output+"/tree.json", map[string]any{"directories": directories, "links": links}),
		files.CopyContents(a.Path+"/public.json", output+"/public.json"),
	)
}

// compress is like gzip --best --no-name.
func compress(data []byte) ([]byte, error) {
	var result bytes.Buffer
	writer, err := gzip.NewWriterLevel(&result, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	_, err = writer.Write(data)
	err = errors.Join(err, writer.Close())
	return result.Bytes(), err
}

// copyFile copies the contents of a file, and has it be executable if the one that it
// replaces is.
func copyFile(source, original, output string) error {
	if err := files.CopyContents(source, output); err != nil {
		return err
	}
	if strings.HasSuffix(output, ".gz") && source != original {
		data, err := os.ReadFile(source)
		if err != nil {
			return err
		}
		if !bytes.HasPrefix(data, []byte("\x1f\x8b")) {
			if data, err = compress(data); err != nil {
				return err
			}
			if err := os.WriteFile(output, data, 0o644); err != nil {
				return err
			}
		}
	}
	info, err := os.Stat(original)
	if err != nil {
		return err
	}
	return os.Chmod(output, 0o644|info.Mode()&0o111)
}

func main() {
	program.Main(func(_ *os.File) error {
		switch arguments := os.Args[1:]; {
		case len(arguments) == 4 && arguments[0] == "strip":
			return strip(arguments[1], arguments[2], arguments[3])
		case len(arguments) == 4 && arguments[0] == "assemble":
			return assemble(arguments[1], arguments[2], arguments[3])
		}
		return errors.New("usage: assemble-artifact strip <strip> <input> <output> | assemble <interface> <files.json> <output>")
	})
}
