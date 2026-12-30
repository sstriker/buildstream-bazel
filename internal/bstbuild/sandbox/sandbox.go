// Package sandbox runs commands in another root directory, using unprivileged
// user namespaces.
//
// Not all workers permit these. Ubuntu, for one, needs the sysctl
// kernel.apparmor_restrict_unprivileged_userns to be 0. The alternative, proot,
// traces all system calls that involve paths, which makes builds a lot slower.
package sandbox

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

// Command is what to run in a sandbox.
type Command struct {
	// Root becomes the root directory.
	Root string
	// Binds has what to mount, and where that is in the sandbox.
	Binds       map[string]string
	Directory   string
	Arguments   []string
	Environment map[string]string
	Output      io.Writer
}

// maximumCommand is how much of a command an error has.
const maximumCommand = 2000

func environment(variables map[string]string) []string {
	result := make([]string, 0, len(variables))
	for name, value := range variables {
		result = append(result, name+"="+value)
	}
	return result
}

// run runs a command. Errors have the last argument, which is what a shell runs.
func run(cmd *exec.Cmd, arguments []string, output io.Writer) error {
	cmd.Stdout, cmd.Stderr = output, output
	err := cmd.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return err
	}
	code := exit.ExitCode()
	if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		code = -int(status.Signal())
	}
	command := ""
	if len(arguments) > 0 {
		command = arguments[len(arguments)-1]
	}
	return fmt.Errorf("command failed with exit code %d:\n%s", code, command[:min(len(command), maximumCommand)])
}

// Proot runs commands without namespaces.
type Proot struct {
	// Rootfs is the directory that has the program, and a root directory with
	// tools. If empty, the current root directory is that already.
	Rootfs string
	// Temporary is what /tmp refers to.
	Temporary string
	Output    io.Writer
}

// Run runs a command with the given root directory.
func (p *Proot) Run(c Command) error {
	arguments := []string{"-0", "-r", c.Root, "-b", "/proc", "-b", "/dev", "-b", p.Temporary + ":/tmp"}
	for source, target := range c.Binds {
		arguments = append(arguments, "-b", source+":"+target)
	}
	arguments = append(arguments, "-w", c.Directory)
	cmd := exec.Command(p.Rootfs+"/proot", append(arguments, c.Arguments...)...)
	cmd.Env = append(environment(c.Environment), "PROOT_TMP_DIR="+p.Temporary)
	return run(cmd, c.Arguments, p.Output)
}

// Tool runs one of our own tools, that can access the given directories.
func (p *Proot) Tool(directory string, accessible []string, command ...string) error {
	if p.Rootfs == "" {
		cmd := exec.Command(command[0], command[1:]...)
		cmd.Dir = directory
		return run(cmd, command, p.Output)
	}
	binds := map[string]string{}
	for _, path := range accessible {
		// Those that an element doesn't have.
		if _, err := os.Stat(path); err == nil && strings.HasPrefix(path, "/") {
			binds[path] = path
		}
	}
	return p.Run(Command{
		Root: p.Rootfs + "/root", Binds: binds, Directory: directory, Arguments: command,
		Environment: map[string]string{"PATH": "/usr/bin", "HOME": "/tmp", "LC_ALL": "C.UTF-8"},
	})
}
