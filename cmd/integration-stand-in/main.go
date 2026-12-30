// integration-stand-in takes the place of programs that integration commands of
// elements run, and writes placeholders instead of what these would write.
//
// Such commands run on the combination of several elements, to create an index
// of what is in there. Most of what uses that combination never reads these.
// So there is no need for the programs to be there, as opposed to placeholders
// of their own, until something does.
//
// Links to this program have to replace the actual ones, which have to be
// renamed to have the extension .actual. The option --tools lists them, which
// are those that a recognizer in internal/recognize/integration knows. If that
// can't tell what a program would write, the actual one runs.
//
// The directory that has this program also has:
//
//	marker        what the first line of placeholders starts with
//	integration   for each time that this took the place of a program, a line of
//	              JSON with its arguments, and what it reads and writes
//	inputs        if there, copies of files that it would read, which have no
//	              other name. See inputs.go.
//
// The marker is followed by "integration:" and the name of the program, so that
// build-tracer can tell which of them has to run after all. The second line has
// the path, in case another command moves the file.
package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/sstriker/buildstream-bazel/internal/recognize"
)

const actualSuffix = ".actual"

// invocation is what this program stores about one that it took the place of.
type invocation struct {
	Tool        string   `json:"tool"`
	Arguments   []string `json:"argv"`
	Directory   string   `json:"cwd"`
	Files       []string `json:"files"`
	Directories []string `json:"directories"`
	Reads       []string `json:"reads"`
	Loads       []string `json:"loads"`
	Environment []string `json:"environment"`
	Inputs      *inputs  `json:"inputs,omitempty"`
	// Written has which files these are, in the order of Files.
	Written []identity `json:"written"`
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--tools" {
		for _, tool := range slices.Sorted(maps.Keys(recognize.IntegrationTools())) {
			fmt.Println(tool)
		}
		return
	}
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "integration-stand-in: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	tool, args := filepath.Base(os.Args[0]), os.Args[1:]
	creates, err := recognize.Integrate(recognize.Integration{
		Driver:      tool,
		Args:        args,
		Environment: os.Environ(),
		Contents: func(path string) (string, error) {
			body, err := os.ReadFile(path)
			return string(body), err
		},
		Glob: filepath.Glob,
	})
	if err != nil {
		return err
	}
	if creates == nil {
		path, err := exec.LookPath(os.Args[0])
		if err != nil {
			return err
		}
		return syscall.Exec(path+actualSuffix, os.Args, os.Environ())
	}
	creates = creates.Absolute(cwd)
	directory := filepath.Dir(executable)
	marker, err := os.ReadFile(filepath.Join(directory, "marker"))
	if err != nil {
		return err
	}
	// Its output can replace some of these.
	log := filepath.Join(directory, "integration")
	earlier, err := placeholders(log)
	if err != nil {
		return err
	}
	found, err := findInputs(filepath.Join(directory, "inputs"), creates.Reads, earlier)
	if err != nil {
		return err
	}
	written := []identity{}
	for _, path := range creates.Directories {
		if err := os.MkdirAll(path, 0o755); err != nil {
			return err
		}
	}
	for _, path := range creates.Files {
		if err := writePlaceholder(path, fmt.Sprintf("%sintegration:%s\n%s\n", strings.TrimSuffix(string(marker), "\n"), tool, path)); err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		written = append(written, identify(info))
	}
	line, err := json.Marshal(invocation{
		Tool: tool, Arguments: os.Args, Directory: cwd,
		Files: creates.Files, Directories: creates.Directories, Reads: creates.Reads,
		Loads: creates.Loads, Environment: os.Environ(), Inputs: found, Written: written,
	})
	if err != nil {
		return err
	}
	return appendLine(log, line)
}

// placeholders returns the paths of what earlier invocations wrote.
func placeholders(log string) (map[identity]string, error) {
	body, err := os.ReadFile(log)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	result := map[identity]string{}
	for line := range strings.Lines(string(body)) {
		var earlier invocation
		if err := json.Unmarshal([]byte(line), &earlier); err != nil {
			return nil, err
		}
		for i, id := range earlier.Written {
			result[id] = earlier.Files[i]
		}
	}
	return result, nil
}

func writePlaceholder(path, body string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// The file could be a link to that of an artifact.
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return os.WriteFile(path, []byte(body), 0o644)
}

func appendLine(path string, line []byte) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}
