// Command test-element runs the tests of an element in the tree that it got built in, see the
// package builttree.
//
//	test-element <sandbox.json> <rootfs> <artifact>
//
// The sandbox is that of run-in-sandbox. Paths are relative to the current directory.
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/actionbox"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/builttree"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/sandbox"
)

// writable returns a directory that can have links to an input.
func writable(input string) (string, error) {
	input, err := filepath.EvalSymlinks(input)
	if err != nil {
		return "", err
	}
	var failures []error
	for _, directory := range []string{os.Getenv("TEST_TMPDIR"), "."} {
		if directory, err = filepath.Abs(directory); err != nil {
			return "", err
		}
		link := filepath.Join(directory, ".linked")
		if err := os.Link(input, link); err != nil {
			failures = append(failures, err)
			continue
		}
		return directory, os.Remove(link)
	}
	return "", errors.Join(failures...)
}

func run(file, rootfs, directory string) error {
	s, err := actionbox.Load(file)
	if err != nil {
		return err
	}
	for name, path := range s.Artifacts {
		if s.Artifacts[name], err = filepath.EvalSymlinks(path); err == nil {
			s.Artifacts[name], err = filepath.Abs(s.Artifacts[name])
		}
		if err != nil {
			return err
		}
	}
	root, err := writable(filepath.Join(directory, "files", builttree.DescriptionFile))
	if err != nil {
		return err
	}
	if rootfs, err = filepath.Abs(rootfs); err != nil {
		return err
	}
	return builttree.Run(s, root, rootfs, directory, os.Stdout)
}

func main() {
	if len(os.Args) != 4 {
		fmt.Fprintf(os.Stderr, "usage: %s <sandbox.json> <rootfs> <artifact>\n", os.Args[0])
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2], os.Args[3]); err != nil {
		var exit *sandbox.ExitError
		if !errors.As(err, &exit) {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(1)
	}
}
