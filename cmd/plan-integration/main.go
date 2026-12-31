// Command plan-integration finds out which files integration commands create in the
// sandbox of an element.
//
//	plan-integration <options.json> <rootfs> <output> [<name>=<path>...]
//
// The options are a JSON object with the "element", and "integration", which has "tools",
// a directory with build-tracer and integration-stand-in, and "actual", as for
// introspect-element. Paths are as for build-element. As there, the output is just
// needed.json if a command needs more than an interface. Otherwise it is plan.json, with
// for each program that integration-stand-in took the place of:
//
//	tool         its name
//	arguments    its arguments
//	cwd          the directory that it ran in
//	files        the paths of what it creates
//	directories  the paths of directories in which only the program knows what it creates
//
// Neither builds nor converters need more than this list to have these files in their
// sandbox, as placeholders. So they only depend on the output of this program. An edit of
// integration-stand-in, or of a definition that it has, only repeats them if that changes.
//
// The exit code is 2 if integration-stand-in itself failed, as opposed to a command.
package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/program"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/sandbox"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

type options struct {
	Element     *bstbuild.Element `json:"element"`
	Integration struct {
		Tools  string   `json:"tools"`
		Actual []string `json:"actual"`
	} `json:"integration"`
}

type invocation struct {
	Tool        string   `json:"tool"`
	Arguments   []string `json:"argv"`
	Directory   string   `json:"cwd"`
	Files       []string `json:"files"`
	Directories []string `json:"directories"`
}

// steps returns each invocation once.
func steps(invocations []invocation) []any {
	list := func(names []string) []string { return append([]string{}, names...) }
	result := []any{}
	for _, i := range invocations {
		step := map[string]any{
			"arguments":   list(i.Arguments[1:]),
			"cwd":         i.Directory,
			"directories": list(i.Directories),
			"files":       list(i.Files),
			"tool":        i.Tool,
		}
		isKnown := false
		for _, other := range result {
			isKnown = isKnown || reflect.DeepEqual(other, step)
		}
		if !isKnown {
			result = append(result, step)
		}
	}
	return result
}

// standInError is what integration-stand-in tells if it fails.
type standInError string

func (e standInError) Error() string {
	return "integration-stand-in failed: " + string(e)
}

func integrate(b *bstbuild.Build) error {
	if err := b.StageDependencies(); err != nil {
		return err
	}
	err := b.Integrate()
	// Commands may have ignored that.
	message, readErr := os.ReadFile(bstbuild.NewObserver(b).Directory + "/errors")
	if readErr == nil {
		return standInError(message)
	} else if !errors.Is(readErr, fs.ErrNotExist) {
		return readErr
	}
	return err
}

func plan(log io.Writer, arguments []string) error {
	o := &options{}
	if err := pyjson.ReadFile(arguments[0], o); err != nil {
		return err
	}
	rootfs, err := filepath.Abs(arguments[1])
	if err != nil {
		return err
	}
	output := arguments[2]
	if err := os.MkdirAll(output, 0o755); err != nil {
		return err
	}
	artifacts, err := artifact.LoadAll(arguments[3:])
	if err != nil {
		return err
	}
	b, err := bstbuild.New(o.Element, bstbuild.Paths{Rootfs: rootfs, Tracer: o.Integration.Tools + "/build-tracer"}, artifacts, log)
	if err != nil {
		return err
	}
	b.UseIntegration(&bstbuild.Integration{StandIn: o.Integration.Tools + "/integration-stand-in", Actual: o.Integration.Actual})
	result := []any{}
	needed, err := b.Attempt(func() error {
		// Without user namespaces, nothing replaces programs.
		if !sandbox.Available() {
			return nil
		}
		if err := integrate(b); err != nil {
			return err
		}
		invocations, err := bstbuild.ReadLines[invocation](bstbuild.NewObserver(b).Directory + "/integration")
		result = steps(invocations)
		return err
	})
	if err != nil {
		return err
	}
	if len(needed) > 0 {
		return pyjson.WriteFile(output+"/needed.json", needed)
	}
	return pyjson.WriteFile(output+"/plan.json", result)
}

func main() {
	failed := false
	program.Main(func(log *os.File) error {
		if len(os.Args) < 4 {
			return fmt.Errorf("usage: %s <options.json> <rootfs> <output> [<name>=<path>...]", os.Args[0])
		}
		err := plan(log, os.Args[1:])
		var standIn standInError
		if failed = errors.As(err, &standIn); failed {
			fmt.Fprintln(log, err)
			return nil
		}
		return err
	})
	if failed {
		os.Exit(2)
	}
}
