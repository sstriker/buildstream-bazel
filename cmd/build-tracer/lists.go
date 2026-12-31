package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// readLists is the directory of --read-lists.
type readLists string

// read returns the names in a list that a process is about to open. It is nil for other files.
// The process has to wait for it, so that the list is still there.
func (l readLists) read(pid int, path string, flags uint64) []string {
	if l == "" || flags&syscall.O_ACCMODE != syscall.O_RDONLY || filepath.Dir(path) != string(l) {
		return nil
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/root%s", pid, path))
	if err != nil {
		return nil
	}
	names := []string{}
	for name := range strings.SplitSeq(string(data), "\n") {
		// The others are directories.
		if name != "" && !strings.HasSuffix(name, "/") {
			names = append(names, name)
		}
	}
	return names
}
