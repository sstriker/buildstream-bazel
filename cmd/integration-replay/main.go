// integration-replay does the same as integration-stand-in did before, without
// having what that needs to find out.
//
// An edit of integration-stand-in or its recognizers changes what it is, but
// hardly ever which files it writes. What only needs these files can use this
// program instead, so that such an edit doesn't repeat it.
//
// Like with integration-stand-in, links to this program replace the actual
// ones. The directory that has it also has:
//
//	marker        what the first line of placeholders starts with
//	plan.json     which files to create. See the type step.
//	integration   for each time that this took the place of a program, a line of
//	              JSON with the files
//
// If the plan doesn't have a command, the actual program runs.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/sstriker/buildstream-bazel/internal/placeholder"
)

// step is what integration-stand-in did for one command.
type step struct {
	Tool string `json:"tool"`
	// Arguments doesn't have the name of the program.
	Arguments   []string `json:"arguments"`
	Directory   string   `json:"cwd"`
	Files       []string `json:"files"`
	Directories []string `json:"directories"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "integration-replay: %v\n", err)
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
	directory := filepath.Dir(executable)
	body, err := os.ReadFile(filepath.Join(directory, "plan.json"))
	if err != nil {
		return err
	}
	var plan []step
	if err := json.Unmarshal(body, &plan); err != nil {
		return err
	}
	tool, args := filepath.Base(os.Args[0]), os.Args[1:]
	i := slices.IndexFunc(plan, func(s step) bool {
		return s.Tool == tool && s.Directory == cwd && slices.Equal(s.Arguments, args)
	})
	if i < 0 {
		return placeholder.Exec()
	}
	if err := placeholder.Create(directory, tool, plan[i].Files, plan[i].Directories); err != nil {
		return err
	}
	return placeholder.Log(filepath.Join(directory, "integration"), map[string][]string{"files": plan[i].Files})
}
