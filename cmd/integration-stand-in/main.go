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
//	errors        if it failed, a line of JSON for each time with the reason, as
//	              commands can ignore that
//	inputs        if there, copies of files that it would read, which have no
//	              other name. See inputs.go.
//
// See internal/placeholder for what is in the files. The program
// integration-replay can do the same again, given what it wrote.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/placeholder"
	"github.com/sstriker/buildstream-bazel/internal/recognize"
)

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
	executable, err := os.Executable()
	if err == nil {
		directory := filepath.Dir(executable)
		if err = run(directory); err != nil {
			err = errors.Join(err, placeholder.Log(filepath.Join(directory, "errors"), err.Error()))
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "integration-stand-in: %v\n", err)
		os.Exit(1)
	}
}

func run(directory string) error {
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
		return placeholder.Exec()
	}
	creates = creates.Absolute(cwd)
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
	if err := placeholder.Create(directory, tool, creates.Files, creates.Directories); err != nil {
		return err
	}
	written := []identity{}
	for _, path := range creates.Files {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		written = append(written, identify(info))
	}
	return placeholder.Log(log, invocation{
		Tool: tool, Arguments: os.Args, Directory: cwd,
		Files: creates.Files, Directories: creates.Directories, Reads: creates.Reads,
		Loads: creates.Loads, Environment: os.Environ(), Inputs: found, Written: written,
	})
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
