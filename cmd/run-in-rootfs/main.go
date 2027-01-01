// Command run-in-rootfs runs a command with a rootfs as its root directory.
//
//	run-in-rootfs <directory of enter.sh> <command> [args...]
//
// It takes the same variables as bonanza/rootfs/enter.sh, and uses that if the worker doesn't
// permit namespaces. That script uses proot, which traces system calls. Programs that use many
// files, like CMake, take several times as long with it.
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/sandbox"
)

func run(enter string, command []string) error {
	if !sandbox.Available() {
		cmd := exec.Command(enter+"/enter.sh", command...)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		return cmd.Run()
	}
	current, err := os.Getwd()
	if err != nil {
		return err
	}
	temporary, err := os.MkdirTemp("", "rootfs-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temporary)
	binds := map[string]string{current: current}
	for _, bind := range strings.Fields(os.Getenv("BIND")) {
		source, target, ok := strings.Cut(bind, ":")
		if !ok {
			target = source
		}
		binds[source] = target
	}
	search := os.Getenv("ROOTFS_PATH")
	if search == "" {
		search = "/usr/bin:/usr/sbin"
	}
	environment := map[string]string{"PATH": search, "HOME": "/root", "LC_ALL": "C.UTF-8", "TMPDIR": "/tmp"}
	for _, variable := range strings.Fields(os.Getenv("ROOTFS_ENV")) {
		name, value, _ := strings.Cut(variable, "=")
		environment[name] = value
	}
	return sandbox.RunInRootfs(enter+"/root", temporary, sandbox.Command{
		Binds: binds, Directory: current, Arguments: command, Environment: environment, Output: os.Stdout, Errors: os.Stderr,
	})
}

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintf(os.Stderr, "usage: %s <directory of enter.sh> <command> [args...]\n", os.Args[0])
		os.Exit(2)
	}
	err := run(os.Args[1], os.Args[2:])
	var failed *sandbox.ExitError
	var exit *exec.ExitError
	switch {
	case errors.As(err, &failed) && failed.Code > 0:
		os.Exit(failed.Code)
	case errors.As(err, &exit) && exit.ExitCode() > 0:
		os.Exit(exit.ExitCode())
	case err != nil:
		fmt.Fprintf(os.Stderr, "%s: %v\n", os.Args[0], err)
		os.Exit(1)
	}
}
