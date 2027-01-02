package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/units"
)

// runningProcess is one that this program runs in.
type runningProcess struct {
	id int
	// isMake is whether it is Make, so that the one before it runs for a target.
	isMake bool
}

// stopCommand ends the command of Make that needs a program which something else creates, if a
// later dry run is to continue after this one. Make then deletes the targets of that command, and
// the later one runs it again. Otherwise it could go on, and use that this failed: a configure
// script would find that the compiler doesn't work.
//
// If there is no such command, the later one has to start from the beginning.
func (s *standIn) stopCommand() error {
	if _, err := os.Stat(filepath.Join(s.directory, "stop")); err != nil {
		return nil
	}
	processes, err := processesOf(os.Getpid())
	if err != nil {
		return err
	}
	i := slices.IndexFunc(processes, func(p runningProcess) bool { return p.isMake })
	if i <= 0 || isFunction(processes[i-1].id, processes[i].id) {
		return appendLines(s.state(units.NotStopped), strings.Join(os.Args, " "))
	}
	command := processes[:i]
	line, err := describeProcess(command[i-1].id)
	if err != nil {
		return err
	}
	if err := appendLines(s.state(units.Stopped), line); err != nil {
		return err
	}
	// Those that wait for others go first, as they could do something else otherwise.
	for _, p := range slices.Backward(command) {
		_ = syscall.Kill(p.id, syscall.SIGKILL)
	}
	select {}
}

// processesOf returns a process, and those that started it in turn.
func processesOf(id int) ([]runningProcess, error) {
	// It could be that this is about another namespace.
	if self, err := os.Readlink("/proc/self"); err != nil || self != strconv.Itoa(os.Getpid()) {
		return nil, nil
	}
	var result []runningProcess
	for id > 1 {
		data, err := os.ReadFile(processFile(id, "stat"))
		if err != nil {
			return nil, err
		}
		// The name is in parentheses, and can have these as well.
		start, end := bytes.IndexByte(data, '('), bytes.LastIndexByte(data, ')')
		fields := strings.Fields(string(data[end+1:]))
		name := string(data[start+1 : end])
		result = append(result, runningProcess{id, name == "make" || name == "gmake"})
		if id, err = strconv.Atoi(fields[1]); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func processFile(id int, names ...string) string {
	return filepath.Join(append([]string{"/proc", strconv.Itoa(id)}, names...)...)
}

// isFunction returns whether Make runs a process for the function "shell", or to assign a
// variable. It then reads what that writes, and ignores that it fails.
func isFunction(id, maker int) bool {
	output, err := os.Readlink(processFile(id, "fd", "1"))
	if err != nil || !strings.HasPrefix(output, "pipe:") {
		return err != nil
	}
	descriptors, err := os.ReadDir(processFile(maker, "fd"))
	if err != nil {
		return true
	}
	return slices.ContainsFunc(descriptors, func(entry os.DirEntry) bool {
		target, err := os.Readlink(processFile(maker, "fd", entry.Name()))
		return err == nil && target == output && entry.Name() != "1" && entry.Name() != "2"
	})
}

// describeProcess returns a [units.Command] as a line.
func describeProcess(id int) (string, error) {
	arguments, err := os.ReadFile(processFile(id, "cmdline"))
	if err != nil {
		return "", err
	}
	directory, err := os.Readlink(processFile(id, "cwd"))
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(units.Command{
		Directory: directory,
		Arguments: strings.Split(strings.TrimSuffix(string(arguments), "\x00"), "\x00"),
	})
	return string(data), err
}
