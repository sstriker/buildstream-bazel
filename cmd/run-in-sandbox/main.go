// Command run-in-sandbox runs a command of an action in the sandbox of an element.
//
//	run-in-sandbox <sandbox.json> <execution root> <directory> <rootfs> <command> [args...]
//
// Programs that generate code need what the element depends on where that gets
// installed, like build systems do. The command sees the execution root at its own
// path in addition, so that any path that Bazel passes remains valid.
//
// The JSON file has the "layout" of the element, in the format of resolve.py, the
// paths of its "artifacts", and the "environment".
package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/actionbox"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/program"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/sandbox"
)

func run(file, root, directory, rootfs string, command []string) error {
	if err := program.FindTemporary(); err != nil {
		return err
	}
	s, err := actionbox.Load(file)
	if err != nil {
		return err
	}
	tree, err := s.Stage(root)
	if err != nil {
		return err
	}
	temporary, err := os.MkdirTemp("", "sandbox-")
	if err != nil {
		return err
	}
	defer func() { _ = errors.Join(os.RemoveAll(temporary), os.RemoveAll(tree.Root)) }()
	// The execution root itself can be below what the other directory takes the place of.
	if below, ok := strings.CutPrefix(root, "/tmp/"); ok {
		if err := os.MkdirAll(temporary+"/"+below, 0o755); err != nil {
			return err
		}
	}
	return actionbox.Run(tree, rootfs, temporary, sandbox.Command{
		Binds: map[string]string{root: root}, Directory: directory, Arguments: command, Environment: s.Variables(),
		Input: os.Stdin, Output: os.Stdout, Errors: os.Stderr,
	})
}

func main() {
	if len(os.Args) < 6 {
		fmt.Fprintf(os.Stderr, "usage: %s <sandbox.json> <execution root> <directory> <rootfs> <command> [args...]\n", os.Args[0])
		os.Exit(2)
	}
	err := run(os.Args[1], os.Args[2], os.Args[3], os.Args[4], os.Args[5:])
	var exit *sandbox.ExitError
	if errors.As(err, &exit) {
		// The command has told why.
		if exit.Code < 0 {
			exit.Code = 128 - exit.Code
		}
		os.Exit(exit.Code)
	} else if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
