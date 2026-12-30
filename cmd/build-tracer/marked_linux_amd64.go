package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// copiers are the programs to which it doesn't matter what files contain. As the
// result has the same marker, reading that gets noticed in turn.
var copiers = map[string]bool{"cp": true, "install": true, "mv": true}

// systemDirectories don't have files with markers.
var systemDirectories = []string{"/bin/", "/dev/", "/proc/", "/sys/", "/usr/bin/", "/usr/libexec/"}

// markedRecorder records which files that lack their contents get used.
type markedRecorder struct {
	marker string
	lock   sync.Mutex
	names  map[string]struct{}
	// Files of the system get opened often, but don't change.
	system sync.Map
}

// opened gets called before a process opens a file for reading.
func (r *markedRecorder) opened(pid int, path string) {
	clean := filepath.Clean(path)
	if !strings.HasPrefix(clean, "/") || slices.ContainsFunc(systemDirectories, func(d string) bool { return strings.HasPrefix(clean, d) }) {
		return
	}
	// The process may have another root directory than this one. Absolute
	// symlinks are relative to that, so this can't leave it to the kernel.
	var name string
	if cached, ok := r.system.Load(path); ok {
		name = cached.(string)
	} else {
		name = r.name("/proc/"+strconv.Itoa(pid)+"/root", path)
		if strings.HasPrefix(clean, "/usr/") {
			r.system.Store(path, name)
		}
	}
	if name == "" {
		return
	}
	program, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
	if err == nil && copiers[filepath.Base(program)] {
		return
	}
	r.lock.Lock()
	defer r.lock.Unlock()
	r.names[name] = struct{}{}
}

// name returns the name in a file. It is empty if that doesn't have a marker.
func (r *markedRecorder) name(root, path string) string {
	fd, err := openInRoot(root, path)
	if err != nil {
		return ""
	}
	defer syscall.Close(fd)
	// Names are paths, which have a limited length.
	buffer := make([]byte, len(r.marker)+syscall.PathMax+1)
	n, err := syscall.Pread(fd, buffer, 0)
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(string(buffer[:n]), "\n")
	if name, ok := strings.CutPrefix(line, r.marker); ok {
		return name
	}
	return ""
}

// runMarked runs a command, and only records which files that have a marker it
// uses. This does without ptrace, so commands run nearly as fast as otherwise.
func runMarked(out, marker string, args []string) int {
	status, names, err := traceMarked(marker, args)
	if err == nil {
		var body []byte
		if body, err = json.Marshal(names); err == nil {
			err = os.WriteFile(out, append(body, '\n'), 0o644)
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "build-tracer: %v\n", err)
		return max(status, 1)
	}
	return status
}

func traceMarked(marker string, args []string) (int, []string, error) {
	program, err := exec.LookPath(args[0])
	if err != nil {
		return 0, nil, err
	}
	sockets, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return 0, nil, fmt.Errorf("socketpair: %w", err)
	}
	sender := os.NewFile(uintptr(sockets[1]), "socket")
	cmd := exec.Command("/proc/self/exe")
	cmd.Args = append([]string{filterArgv0, readsAll, program}, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.ExtraFiles = []*os.File{sender}
	err = cmd.Start()
	sender.Close()
	if err != nil {
		syscall.Close(sockets[0])
		return 0, nil, err
	}
	recorder := &markedRecorder{marker: marker, names: map[string]struct{}{}}
	if listener := receiveListener(sockets[0]); listener >= 0 {
		handleNotifications(listener, func(n *notification) {
			directory, path := int32(n.args[0]), n.args[1]
			if n.nr == syscall.SYS_OPEN {
				directory, path = atFdcwd, n.args[0]
			}
			pid := int(n.pid)
			name := readCString(pid, uintptr(path), 4096)
			if !filepath.IsAbs(name) {
				// This doesn't simplify the path, as it can have symlinks.
				name = openDirectory(pid, directory) + "/" + name
			}
			recorder.opened(pid, name)
		})
	}
	// If there is no listener, the process that failed to create it tells why.
	_ = cmd.Wait()
	names := slices.AppendSeq([]string{}, maps.Keys(recorder.names))
	slices.Sort(names)
	status, _ := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if status.Signaled() {
		return 128 + int(status.Signal()), names, nil
	}
	return status.ExitStatus(), names, nil
}
