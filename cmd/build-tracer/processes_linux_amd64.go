//go:build linux && amd64

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// process is a program that ran, or a copy of one that continued without
// running another, like a subshell. The latter has no arguments. A process that
// replaces itself by another program counts as the parent of that.
type process struct {
	ID      int `json:"id"`
	Parent  int `json:"parent"`
	Process int `json:"pid"`
	// Replaces is whether it is the same process as its parent.
	Replaces  bool     `json:"replaces,omitempty"`
	Directory string   `json:"cwd,omitempty"`
	Program   string   `json:"program,omitempty"`
	Arguments []string `json:"argv,omitempty"`
	// Environment has the variables of processes that make started, and of the
	// script with which Automake runs a test, for as far as they differ from those of the command that got traced.
	Environment map[string]string `json:"environment,omitempty"`
	// Files has what it did to files below the source root, in order.
	Files []fileAccess `json:"files,omitempty"`
	// Start and End are the time since the command got started, in milliseconds.
	Start int64 `json:"start"`
	End   int64 `json:"end"`
	// Processor is how much time it used on a processor, in milliseconds. It
	// includes that of the processes that it waited for.
	Processor int64 `json:"processor"`

	// opened has what is in Files already.
	opened map[string]bool
}

// fileAccess is something that a process did to a file.
type fileAccess struct {
	// Order is unique, and increases over time.
	Order int64 `json:"order"`
	// Path is relative to the source root.
	Path string `json:"path"`
	// Kind is one of the constants below.
	Kind string `json:"kind"`
}

const (
	accessRead = "read"
	// accessInspect is how compiler-stand-in reads files, of which the contents
	// don't matter to it.
	accessInspect = "inspect"
	// accessWrite replaces the file, or creates it.
	accessWrite = "write"
	// accessUpdate retains what it had, like when appending to a file.
	accessUpdate = "update"
	// accessList reads the names of the files in a directory.
	accessList = "list"
	// accessRemove is also of the former name of a file that got renamed.
	accessRemove = "remove"
)

// processRecorder records which process does what (--out-processes).
type processRecorder struct {
	lock    sync.Mutex
	prefix  string
	started time.Time
	order   int64
	all     []*process
	current map[int]*process
	lists   readLists
	// names has each path that readAll() recorded once.
	names map[string]string
	// threads maps the ID of threads, other than the main one, to that of
	// their process.
	threads map[int]int
	// environment is that of the first process.
	environment map[string]string
}

func newProcessRecorder(sourceRoot string) *processRecorder {
	return &processRecorder{
		prefix:  filepath.Clean(sourceRoot) + "/",
		started: time.Now(),
		current: map[int]*process{},
		threads: map[int]int{},
		names:   map[string]string{},
	}
}

func (r *processRecorder) now() int64 { return time.Since(r.started).Milliseconds() }

// add requires the lock.
func (r *processRecorder) add(pid int, parent *process) *process {
	p := &process{ID: len(r.all) + 1, Process: pid, Start: r.now(), End: -1, opened: map[string]bool{}}
	if parent != nil {
		p.Parent = parent.ID
	}
	r.all = append(r.all, p)
	r.current[pid] = p
	return p
}

// of returns the process that a thread is of. It requires the lock.
func (r *processRecorder) of(tid int) *process {
	if p := r.current[tid]; p != nil {
		return p
	}
	if p := r.current[r.threads[tid]]; p != nil {
		return p
	}
	// The system uses numbers again, so what was a thread can be a process now.
	delete(r.threads, tid)
	pid, parent := processOf(tid)
	if pid != tid && pid != 0 {
		r.threads[tid] = pid
		if p := r.current[pid]; p != nil {
			return p
		}
	}
	// Its parent has yet to stop for having created it. It can't have ended.
	return r.add(max(pid, 0), r.current[parent])
}

// processOf returns the process of a thread, and the parent of that.
func processOf(tid int) (pid, parent int) {
	body, err := os.ReadFile("/proc/" + strconv.Itoa(tid) + "/status")
	if err != nil {
		return tid, 0
	}
	for line := range strings.Lines(string(body)) {
		name, value, _ := strings.Cut(line, ":")
		switch name {
		case "Tgid":
			pid, _ = strconv.Atoi(strings.TrimSpace(value))
		case "PPid":
			parent, _ = strconv.Atoi(strings.TrimSpace(value))
			return pid, parent
		}
	}
	return pid, parent
}

// forked gets called when a thread created another one, or a process.
func (r *processRecorder) forked(parent, child int) {
	if r == nil {
		return
	}
	r.lock.Lock()
	defer r.lock.Unlock()
	if pid, _ := processOf(child); pid != child && pid != 0 {
		r.threads[child] = pid
		return
	}
	delete(r.threads, child)
	if r.current[child] == nil {
		r.add(child, r.of(parent))
	}
}

// executed gets called when a process started to run another program.
func (r *processRecorder) executed(pid int, st *pidState) {
	if r == nil {
		return
	}
	r.lock.Lock()
	defer r.lock.Unlock()
	// This ends all others, without a message if one of these is what did it.
	maps.DeleteFunc(r.threads, func(_, process int) bool { return process == pid })
	p := r.of(pid)
	if p.Program != "" {
		p.End = r.now()
		p = r.add(pid, p)
		p.Replaces = true
	}
	p.Directory, p.Program, p.Arguments = st.execCwd, st.execPath, st.execArgv
	if r.environment == nil {
		r.environment = environmentOf(pid)
	}
	if parent := r.starter(p); parent != nil && isMake(parent.Program) || isTestDriver(st.execArgv) {
		p.Environment = changes(r.environment, environmentOf(pid))
	}
}

// starter returns the program that started a process.
func (r *processRecorder) starter(p *process) *process {
	for p.Parent != 0 {
		p = r.all[p.Parent-1]
		if p.Program != "" {
			return p
		}
	}
	return nil
}

// isTestDriver returns whether a command runs the script that Automake has for that. What starts
// it can set variables for a test.
func isTestDriver(arguments []string) bool {
	return slices.ContainsFunc(arguments[:min(2, len(arguments))], func(a string) bool { return filepath.Base(a) == "test-driver" })
}

func isMake(program string) bool {
	switch filepath.Base(program) {
	case "make", "gmake", "ninja":
		return true
	}
	return false
}

func environmentOf(pid int) map[string]string {
	result := map[string]string{}
	body, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
	if err != nil {
		return result
	}
	for _, v := range strings.Split(string(body), "\x00") {
		if name, value, ok := strings.Cut(v, "="); ok {
			result[name] = value
		}
	}
	return result
}

// changes returns the variables that differ, without those that only tell about
// make and shells themselves.
func changes(before, after map[string]string) map[string]string {
	result := map[string]string{}
	for name, value := range after {
		switch name {
		case "_", "PWD", "OLDPWD", "SHLVL", "MAKEFLAGS", "MFLAGS", "MAKELEVEL", "MAKEOVERRIDES", "MAKE_TERMOUT", "MAKE_TERMERR":
			continue
		}
		if previous, ok := before[name]; !ok || previous != value {
			result[name] = value
		}
	}
	return result
}

// exited gets called when a thread is gone.
func (r *processRecorder) exited(tid int, usage *syscall.Rusage) {
	if r == nil {
		return
	}
	r.lock.Lock()
	defer r.lock.Unlock()
	delete(r.threads, tid)
	if p := r.current[tid]; p != nil {
		p.End = r.now()
		p.Processor = (usage.Utime.Nano() + usage.Stime.Nano()) / int64(time.Millisecond)
		delete(r.current, tid)
	}
}

// access gets called for each file that a thread uses. Failures to change files
// aren't known, as this gets called before that happens.
func (r *processRecorder) access(tid int, path, kind string) {
	rel, ok := strings.CutPrefix(filepath.Clean(path), r.prefix)
	if !ok {
		return
	}
	r.lock.Lock()
	defer r.lock.Unlock()
	p := r.of(tid)
	if kind == accessInspect {
		if p.opened[kind+rel] {
			return
		}
		p.opened[kind+rel] = true
	} else if kind == accessRead || kind == accessList {
		if p.opened[rel] {
			return
		}
		p.opened[rel] = true
	} else {
		// It may read what it wrote, which differs from what it was before.
		delete(p.opened, rel)
	}
	r.order++
	p.Files = append(p.Files, fileAccess{Order: r.order, Path: rel, Kind: kind})
}

// call handles a system call that a thread is about to perform.
func (r *processRecorder) call(tid int, number int32, args [6]uint64) {
	path := func(directory, name uint64) string {
		return resolveOpenPath(tid, int32(directory), readCString(tid, uintptr(name), 4096))
	}
	const workingDirectory = ^uint64(99) // AT_FDCWD
	switch number {
	case syscall.SYS_OPENAT:
		r.open(tid, path(args[0], args[1]), args[2])
	case syscall.SYS_RENAME:
		r.rename(tid, path(workingDirectory, args[0]), path(workingDirectory, args[1]), true)
	case syscall.SYS_RENAMEAT, sysRenameat2:
		r.rename(tid, path(args[0], args[1]), path(args[2], args[3]), true)
	case syscall.SYS_LINK:
		r.rename(tid, path(workingDirectory, args[0]), path(workingDirectory, args[1]), false)
	case syscall.SYS_LINKAT:
		r.rename(tid, path(args[0], args[1]), path(args[2], args[3]), false)
	case syscall.SYS_UNLINK:
		r.remove(tid, path(workingDirectory, args[0]))
	case syscall.SYS_UNLINKAT:
		if args[2]&atRemoveDirectory == 0 {
			r.remove(tid, path(args[0], args[1]))
		}
	case syscall.SYS_SYMLINK:
		r.access(tid, path(workingDirectory, args[1]), accessWrite)
	case syscall.SYS_SYMLINKAT:
		r.access(tid, path(args[1], args[2]), accessWrite)
	}
}

// open gets called before a file gets opened.
func (r *processRecorder) open(tid int, path string, flags uint64) {
	if names := r.lists.read(tid, path, flags); names != nil {
		r.readAll(tid, names)
		return
	}
	if !strings.HasPrefix(path, r.prefix) {
		return
	}
	exists := func() bool { return canOpen(tid, path, flags) }
	switch {
	case flags&oPath != 0:
	case flags&syscall.O_ACCMODE == syscall.O_RDWR && flags&syscall.O_NONBLOCK != 0:
		if exists() {
			r.access(tid, path, accessInspect)
		}
	case flags&syscall.O_ACCMODE != syscall.O_RDONLY:
		if flags&(syscall.O_TRUNC|syscall.O_EXCL) == 0 && exists() {
			r.access(tid, path, accessUpdate)
		} else {
			r.access(tid, path, accessWrite)
		}
	case flags&syscall.O_DIRECTORY != 0:
		if exists() {
			r.access(tid, path, accessList)
		}
	default:
		if !r.hasRead(tid, path) && exists() {
			r.access(tid, path, accessRead)
		}
	}
}

// readAll records that a process read several files.
func (r *processRecorder) readAll(tid int, names []string) {
	r.lock.Lock()
	defer r.lock.Unlock()
	p := r.of(tid)
	for _, name := range names {
		rel, ok := strings.CutPrefix(name, r.prefix)
		if !ok || p.opened[rel] {
			continue
		}
		// Processes tend to read the same ones.
		if known, ok := r.names[rel]; ok {
			rel = known
		} else {
			rel = strings.Clone(rel)
			r.names[rel] = rel
		}
		p.opened[rel] = true
		r.order++
		p.Files = append(p.Files, fileAccess{Order: r.order, Path: rel, Kind: accessRead})
	}
}

// hasRead returns whether a read is known already, so that there is no need to
// look it up again.
func (r *processRecorder) hasRead(tid int, path string) bool {
	r.lock.Lock()
	defer r.lock.Unlock()
	p := r.current[tid]
	return p != nil && p.opened[strings.TrimPrefix(path, r.prefix)]
}

func (r *processRecorder) rename(tid int, from, to string, removes bool) {
	if !isFile(tid, from) {
		return
	}
	r.access(tid, from, accessRead)
	if removes {
		r.access(tid, from, accessRemove)
	}
	r.access(tid, to, accessWrite)
}

func (r *processRecorder) remove(tid int, path string) {
	if strings.HasPrefix(path, r.prefix) && isFile(tid, path) {
		r.access(tid, path, accessRemove)
	}
}

// isFile returns whether there is a file or link that a thread refers to by path.
func isFile(tid int, path string) bool {
	info, err := os.Lstat("/proc/" + strconv.Itoa(tid) + "/root" + path)
	return err == nil && !info.IsDir()
}

// write stores one process per line, in the order in which they started.
func (r *processRecorder) write(path string) error {
	r.lock.Lock()
	defer r.lock.Unlock()
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	for _, p := range r.all {
		if p.End < 0 {
			p.End = r.now()
		}
		if err := encoder.Encode(p); err != nil {
			f.Close()
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

const (
	sysRenameat2      = 316
	atRemoveDirectory = 0x200
)

// changingCalls are those that create, replace or remove a file, other than openat().
var changingCalls = []uint32{
	syscall.SYS_RENAME, syscall.SYS_RENAMEAT, sysRenameat2,
	syscall.SYS_LINK, syscall.SYS_LINKAT, syscall.SYS_SYMLINK, syscall.SYS_SYMLINKAT,
	syscall.SYS_UNLINK, syscall.SYS_UNLINKAT,
}

// selectChanges returns the part of a filter that performs an action for these,
// given that the number of the system call is loaded.
func selectChanges(action uint32) []syscall.SockFilter {
	var program []syscall.SockFilter
	for _, number := range slices.Concat(changingCalls, []uint32{syscall.SYS_OPENAT}) {
		program = append(program,
			syscall.SockFilter{Code: syscall.BPF_JMP | syscall.BPF_JEQ | syscall.BPF_K, Jf: 1, K: number},
			syscall.SockFilter{Code: syscall.BPF_RET | syscall.BPF_K, K: action})
	}
	return program
}
