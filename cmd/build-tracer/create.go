package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
)

// creator runs a program to have it write a file that a process is about to open, if there
// isn't one yet or it is empty. That's for files that take a while to create, and that aren't
// always needed. What it opens can be a link to one.
type creator struct {
	directory, program string
}

// open gets called before that happens, while the process is suspended. If it isn't possible
// to write the file, the process finds out itself.
func (c *creator) open(path string) {
	if c == nil {
		return
	}
	if target, err := os.Readlink(path); err == nil {
		path = target
	}
	if filepath.Dir(path) != c.directory {
		return
	}
	if info, err := os.Stat(path); err == nil && info.Size() > 0 {
		return
	}
	if err := c.create(path); err != nil {
		fmt.Fprintf(os.Stderr, "build-tracer: create %s: %v\n", path, err)
	}
}

func (c *creator) create(path string) error {
	reader, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	defer reader.Close()
	command := exec.Command(c.program, path)
	command.Stderr = os.Stderr
	command.ExtraFiles = []*os.File{writer}
	err = command.Start()
	writer.Close()
	if err != nil {
		return err
	}
	// Tracing waits for any child process, including this one. So go by it closing the pipe.
	_, err = io.Copy(io.Discard, reader)
	return err
}
