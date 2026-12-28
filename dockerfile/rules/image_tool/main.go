// image-tool does what the instructions of a Dockerfile describe.
//
//	image-tool <operation> <options.json>
//	image-tool compiler <root directory> <program> [<argument>...]
//	image-tool run-image <image.tar> [<command> [<argument>...]]
//
// The rules in defs.bzl and repositories.bzl use it. It only consists of what
// Go's standard library has, and runs commands by means of user namespaces, so
// that workers don't need to provide anything.
//
// If it has another name, it takes the place of a build tool. See build_tool.go.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// options are those of all operations.
type options struct {
	Actions   []action           `json:"actions"`
	Config    string             `json:"config"`
	Context   json.RawMessage    `json:"context"`
	Converter string             `json:"converter"`
	Copies    [][]action         `json:"copies"`
	Exclude   []string           `json:"exclude"`
	Files     map[string]placed  `json:"files"`
	Layers    []layer            `json:"layers"`
	Links     string             `json:"links"`
	Name      string             `json:"name"`
	Ninja     string             `json:"ninja"`
	Output    string             `json:"output"`
	Packages  *[]string          `json:"packages"`
	RootFS    string             `json:"rootfs"`
	Sources   map[string][]layer `json:"sources"`
	Step      step               `json:"step"`
	Steps     []step             `json:"steps"`
}

var operations = map[string]func(*options) error{
	"context": splitContext,
	"convert": convert,
	"copy":    copyFiles,
	"index":   writeIndex,
	"link":    link,
	"oci":     writeImage,
	"rootfs":  writeRootFS,
	"run":     runCommand,
}

func main() {
	syscall.Umask(0o022)
	name := filepath.Base(os.Args[0])
	switch name {
	case "cmake", "make", "ninja", "placeholder":
		buildTool(name, os.Args[1:])
		return
	}
	err := errors.New("usage: image-tool <operation> <options.json>")
	if len(os.Args) > 2 {
		err = perform(os.Args[1], os.Args[2:])
	}
	var status *exec.ExitError
	if errors.As(err, &status) {
		os.Exit(status.ExitCode())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "image-tool:", err)
		os.Exit(1)
	}
}

func perform(operation string, arguments []string) error {
	switch operation {
	case "compiler":
		return runCompiler(arguments)
	case "run-image":
		return runImage(arguments[0], arguments[1:])
	case enterCompiler:
		return inCompiler(arguments)
	case enterSandbox:
		return inSandbox(arguments[0])
	}
	f := operations[operation]
	if f == nil {
		return fmt.Errorf("unknown operation %s", operation)
	}
	o := &options{}
	if err := readJSON(arguments[0], o); err != nil {
		return err
	}
	return f(o)
}

func readJSON(path string, into any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, into); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func writeJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

// withTemporary calls a function with a new directory, next to what gets created
// as other file systems may not support overlay mounts.
func withTemporary(f func(directory string) error) error {
	here, err := os.Getwd()
	if err != nil {
		return err
	}
	directory, err := os.MkdirTemp(here, "image-tool-")
	if err != nil {
		return err
	}
	defer func() {
		// Without permissions, the content of a directory can't be removed.
		_ = filepath.WalkDir(directory, func(path string, d os.DirEntry, _ error) error {
			if d != nil && d.IsDir() {
				_ = os.Chmod(path, 0o700)
			}
			return nil
		})
		_ = os.RemoveAll(directory)
	}()
	return f(directory)
}
