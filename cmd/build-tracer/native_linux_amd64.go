//go:build linux && amd64

package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// nativeBackendAvailable reports whether the build target
// supports the native ptrace backend. Compiled-in via the
// linux+amd64 build constraint on this file; the fallback
// (`native_other.go`) returns false on every other GOOS/GOARCH.
func nativeBackendAvailable() bool { return true }

// runNative spawns the build command under PTRACE_TRACEME,
// follows every fork/vfork/clone, and captures every successful
// execve into an strace-compatible text file.
//
// Output format mirrors `strace -f -e trace=execve` so
// convert-element-trace' existing parser handles both
// backends without changes:
//
//	1234  execve("/usr/bin/cc", ["cc", "-O2", "-o", "x", "x.c"], 0x0) = 0
//
// Returns the wrapped command's exit status (or 1 on tracer
// errors). Linux/amd64 only: register layout, syscall number,
// and argument calling convention are arch-specific; non-amd64
// targets fall back to the strace shim.
// pidState carries the per-tracee bookkeeping the loop needs
// across stops: whether the next syscall stop is enter or
// exit, plus argv/path/cwd captured at enter (so we can emit
// them on exit when we know the return value).
//
// openat capture: when a source root is provided,
// openat-enter saves the path + flags so openat-exit can
// emit (or skip) based on the return value. Only successful
// reads (rax >= 0) emit; failed-open events are noise.
type pidState struct {
	// attached is false until the SIGSTOP that new tracees start with. That
	// is only there for the tracer: delivering it would stop the process.
	attached     bool
	atEnter      bool
	execPath     string
	execArgv     []string
	execCwd      string
	openPath     string
	openFlags    uint64
	openCaptured bool
}

// readRecorder selects the reads to emit: the first one of each file below the
// source root. Compilers open the same headers for each source file, of which
// there are thousands in large projects.
type readRecorder struct {
	lists  readLists
	prefix string
	// Protects seen.
	lock sync.Mutex
	seen map[string]struct{}
	// everything is set to also record reads of other files, which don't
	// become part of the trace.
	everything bool
	// generated is the directory to copy sources to that did not exist when
	// the command got started.
	generated string
	started   time.Time
	create    *creator
}

// sourceExtensions are those of files that compilers read, for as far as builds
// tend to generate them.
var sourceExtensions = map[string]bool{
	".C": true, ".S": true, ".c": true, ".cc": true, ".cpp": true, ".cxx": true,
	".def": true, ".h": true, ".hh": true, ".hpp": true, ".inc": true, ".s": true,
}

// record gets called for files that wants() selects, if opening them succeeds.
func (r *readRecorder) record(w io.Writer, pid int, path string, flags uint64, fd int64) {
	r.lock.Lock()
	_, seen := r.seen[path]
	r.seen[path] = struct{}{}
	r.lock.Unlock()
	if seen {
		return
	}
	if err := r.opened(path); err != nil {
		fmt.Fprintf(os.Stderr, "build-tracer: %v\n", err)
	}
	if r.inSource(path) {
		emitOpenat(w, pid, path, flags, fd)
	}
}

// opened gets called once for each file.
func (r *readRecorder) opened(path string) error {
	// Those of configure scripts are not of interest.
	if r.generated == "" || !r.inSource(path) || !filepath.IsAbs(path) || !sourceExtensions[filepath.Ext(path)] || strings.HasPrefix(filepath.Base(path), "conftest") {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.ModTime().Before(r.started) {
		return nil
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	copied := filepath.Join(r.generated, strings.TrimPrefix(filepath.Clean(path), r.prefix))
	if err := os.MkdirAll(filepath.Dir(copied), 0o755); err != nil {
		return err
	}
	return os.WriteFile(copied, body, 0o644)
}

func (r *readRecorder) inSource(path string) bool {
	return r.prefix != "" && (!filepath.IsAbs(path) || strings.HasPrefix(filepath.Clean(path), r.prefix))
}

// write stores the paths of all files that are outside of the source root.
func (r *readRecorder) write(path string) error {
	r.lock.Lock()
	defer r.lock.Unlock()
	paths := map[string]struct{}{}
	for p := range r.seen {
		if filepath.IsAbs(p) && !r.inSource(p) {
			paths[filepath.Clean(p)] = struct{}{}
		}
	}
	body, err := json.MarshalIndent(slices.Sorted(maps.Keys(paths)), "", "")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(body, '\n'), 0o644)
}

// wants returns whether to record that a file gets opened, if that succeeds.
func (r *readRecorder) wants(path string, flags uint64) bool {
	// O_RDONLY = 0; access mode lives in the low 2 bits. Writes don't
	// belong in the read oracle.
	const oAccMode = 3
	if flags&oAccMode != 0 {
		return false
	}
	if !r.everything && !r.inSource(path) {
		return false
	}
	r.lock.Lock()
	defer r.lock.Unlock()
	_, seen := r.seen[path]
	return !seen
}

// recordAll does what record does, for a list.
func (r *readRecorder) recordAll(w io.Writer, pid int, names []string) {
	for _, name := range names {
		if r.wants(name, syscall.O_RDONLY) {
			r.record(w, pid, strings.Clone(name), syscall.O_RDONLY|syscall.O_CLOEXEC, 3)
		}
	}
}

// lockedWriter allows multiple threads to write to a file.
type lockedWriter struct {
	lock sync.Mutex
	w    io.Writer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.lock.Lock()
	defer w.lock.Unlock()
	return w.w.Write(p)
}

// resume lets a tracee run up to its next stop: the exit of the system
// call that it is performing, or the next one that the filter selects.
func (st *pidState) resume(pid, signal int) error {
	if st.atEnter {
		return syscall.PtraceCont(pid, signal)
	}
	return syscall.PtraceSyscall(pid, signal)
}

// startTraced runs a command, which gets to a stop for each system call of
// interest from then on. The socket is for passing on where to receive
// notifications of reads, and is only used by readsNotify.
func startTraced(args []string, reads string, socket *os.File) (int, error) {
	program, err := exec.LookPath(args[0])
	if err != nil {
		return 0, err
	}
	// Run the command by way of this program, which installs a
	// filter to only have the system calls of interest stop.
	cmd := exec.Command("/proc/self/exe")
	cmd.Args = append([]string{filterArgv0, reads, program}, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if socket != nil {
		cmd.ExtraFiles = []*os.File{socket}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Ptrace: true}
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("start child: %w", err)
	}
	rootPid := cmd.Process.Pid

	// Cmd.Start() with Ptrace=true does fork+PTRACE_TRACEME+exec;
	// the child stops at SIGTRAP after exec. Wait for that stop.
	var ws syscall.WaitStatus
	if _, err := syscall.Wait4(rootPid, &ws, 0, nil); err != nil {
		return 0, fmt.Errorf("initial wait: %w", err)
	}
	if !ws.Stopped() {
		return 0, fmt.Errorf("child not stopped after exec: %v", ws)
	}

	// Set options on the root tracee. New children inherit them
	// automatically via PTRACE_O_TRACE{FORK,VFORK,CLONE}, so we
	// only call SetOptions once.
	opts := syscall.PTRACE_O_TRACESYSGOOD |
		syscall.PTRACE_O_TRACEFORK |
		syscall.PTRACE_O_TRACEVFORK |
		syscall.PTRACE_O_TRACECLONE |
		syscall.PTRACE_O_TRACEEXEC |
		ptraceOTraceSeccomp
	if err := syscall.PtraceSetOptions(rootPid, opts); err != nil {
		return 0, fmt.Errorf("PTRACE_SETOPTIONS: %w", err)
	}
	if err := syscall.PtraceCont(rootPid, 0); err != nil {
		return 0, fmt.Errorf("PTRACE_CONT: %w", err)
	}
	return rootPid, nil
}

func runNative(out string, args []string, options nativeOptions) int {
	sourceRoot, outReads := options.sourceRoot, options.outReads
	// ptrace requires every ptrace call for a given tracee to
	// come from the same OS thread. Lock for the entire trace
	// so the Go runtime doesn't reschedule us mid-loop.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	file, err := os.Create(out)
	if err != nil {
		fmt.Fprintf(os.Stderr, "build-tracer: open trace: %v\n", err)
		return 1
	}
	defer file.Close()
	traceFile := &lockedWriter{w: file}

	readMode := readsIgnored
	var receiver int
	var sender *os.File
	var processes *processRecorder
	if options.outProcesses != "" {
		processes = newProcessRecorder(sourceRoot)
		processes.lists = options.lists
	}
	if sourceRoot != "" || outReads != "" {
		readMode = readsStop
		if !options.stopReads {
			readMode = readsNotify
			sockets, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
			if err != nil {
				fmt.Fprintf(os.Stderr, "build-tracer: socketpair: %v\n", err)
				return 1
			}
			receiver, sender = sockets[0], os.NewFile(uintptr(sockets[1]), "socket")
		}
	}
	selected := readMode
	if processes != nil {
		selected += changesSuffix
	}
	rootPid, err := startTraced(args, selected, sender)
	if err != nil {
		fmt.Fprintf(os.Stderr, "build-tracer: %v\n", err)
		return 1
	}

	// Per-PID state: tracking whether the next syscall stop
	// is enter or exit; argv/path captured at enter so we can
	// emit them on exit (when we know the return value). New
	// children added on PTRACE_EVENT_FORK / VFORK / CLONE.
	states := map[int]*pidState{
		rootPid: {attached: true, atEnter: true},
	}

	var reads *readRecorder
	if sourceRoot != "" || outReads != "" {
		reads = &readRecorder{
			lists:      options.lists,
			everything: outReads != "",
			create:     options.create,
			seen:       map[string]struct{}{},
			generated:  options.outGenerated,
			// Clocks of file systems may be behind a bit.
			started: time.Now().Add(-time.Second),
		}
		if sourceRoot != "" {
			reads.prefix = filepath.Clean(sourceRoot) + "/"
		}
		if readMode == readsNotify {
			sender.Close()
			go recordNotifications(receiver, traceFile, reads, processes)
		}
	}

	rootExit := 0
	for len(states) > 0 {
		stops, err := waitForStops(states, func(pid int, ws syscall.WaitStatus, usage *syscall.Rusage) {
			processes.exited(pid, usage)
			if pid == rootPid {
				rootExit = ws.ExitStatus()
				if ws.Signaled() {
					rootExit = 128 + int(ws.Signal())
				}
			}
		})
		if errors.Is(err, syscall.ECHILD) {
			break
		} else if err != nil {
			fmt.Fprintf(os.Stderr, "build-tracer: Wait4: %v\n", err)
			return 1
		}
		for _, stop := range stops {
			st := states[stop.pid]
			if st == nil {
				// Something killed it since.
				continue
			}
			signal := 0
			if stop.status.Stopped() {
				st, signal = handleStop(stop.pid, stop.status, states, traceFile, reads, processes)
			}
			// If this fails, the tracee likely exited. Waiting for stops reaps it.
			_ = st.resume(stop.pid, signal)
		}
	}

	if outReads != "" {
		if err := reads.write(outReads); err != nil {
			fmt.Fprintf(os.Stderr, "build-tracer: %v\n", err)
			return max(rootExit, 1)
		}
	}
	if processes != nil {
		if err := processes.write(options.outProcesses); err != nil {
			fmt.Fprintf(os.Stderr, "build-tracer: %v\n", err)
			return max(rootExit, 1)
		}
	}
	return rootExit
}

// stop is that of a tracee, until it gets resumed.
type stop struct {
	pid    int
	status syscall.WaitStatus
}

// waitForStops waits until there is a stop, and returns all that there are by then, with
// older processes first, so parents before their children. It calls exited for processes that end.
//
// Linux returns those of newer processes first. Resuming these before looking for others
// would have older ones wait for as long as there is something to do, which can take minutes.
func waitForStops(states map[int]*pidState, exited func(int, syscall.WaitStatus, *syscall.Rusage)) ([]stop, error) {
	var result []stop
	for options := 0; ; {
		var ws syscall.WaitStatus
		var usage syscall.Rusage
		pid, err := syscall.Wait4(-1, &ws, options, &usage)
		switch {
		case errors.Is(err, syscall.EINTR):
			continue
		case err != nil && len(result) == 0 && options == 0:
			return nil, err
		case err != nil || pid == 0:
			slices.Reverse(result)
			return result, nil
		}
		options = syscall.WNOHANG
		if ws.Exited() || ws.Signaled() {
			// Another process can have the same ID from here on.
			exited(pid, ws, &usage)
			delete(states, pid)
			continue
		}
		if states[pid] == nil {
			// It surfaced before the notification of its parent. Its next stop is the
			// enter of a system call.
			states[pid] = &pidState{atEnter: true}
		}
		result = append(result, stop{pid, ws})
	}
}

// handleStop processes the stop of a tracee. It returns the state that the
// tracee has from then on, and the signal to deliver when resuming it.
func handleStop(pid int, ws syscall.WaitStatus, states map[int]*pidState, w io.Writer, reads *readRecorder, processes *processRecorder) (*pidState, int) {
	st := states[pid]
	stopSig := ws.StopSignal()

	// Decode the stop reason. Three cases of interest:
	//   1. PTRACE_O_TRACE{FORK,VFORK,CLONE,EXEC} events:
	//      stopSig == SIGTRAP, status's high bits encode
	//      PTRACE_EVENT_*. New child: register state.
	//      PTRACE_EVENT_SECCOMP: a system call that the
	//      filter selects is about to be performed.
	//   2. Syscall stop: stopSig == SIGTRAP|0x80
	//      (because of PTRACE_O_TRACESYSGOOD). Only
	//      requested for the exit of selected ones.
	//   3. Other signal: pass through.
	switch {
	case stopSig == syscall.SIGTRAP|0x80:
		handleSyscallStop(pid, st, w, reads, processes)
	case stopSig == syscall.SIGTRAP:
		event := ws.TrapCause()
		switch event {
		case syscall.PTRACE_EVENT_FORK,
			syscall.PTRACE_EVENT_VFORK,
			syscall.PTRACE_EVENT_CLONE:
			newPid, err := syscall.PtraceGetEventMsg(pid)
			if err == nil {
				if _, ok := states[int(newPid)]; !ok {
					states[int(newPid)] = &pidState{atEnter: true}
				}
				processes.forked(pid, int(newPid))
			}
		case syscall.PTRACE_EVENT_EXEC:
			// Successful exec — the syscall-exit stop
			// follows; argv we captured at enter is
			// emitted there. If another thread than the
			// main one performed it, that thread now has
			// the PID of the main one.
			if former, err := syscall.PtraceGetEventMsg(pid); err == nil && int(former) != pid && states[int(former)] != nil {
				states[pid] = states[int(former)]
				st = states[pid]
				delete(states, int(former))
			}
		case ptraceEventSeccomp:
			st.atEnter = true
			handleSyscallStop(pid, st, w, reads, processes)
		}
	case stopSig == syscall.SIGSTOP && !st.attached:
		st.attached = true
	default:
		// Real signal — pass it on.
		return st, int(stopSig)
	}
	return st, 0
}

// handleSyscallStop processes one syscall-enter or syscall-exit
// stop. On enter for execve (rax syscall number 59 on amd64),
// captures argv from the tracee's memory; on the matching exit
// with rax == 0 (success), emits the trace line.
//
// When reads is set, also handles openat (syscall 257):
// captures the path + flags arg at enter; on exit, if the
// return value is a non-negative fd (= the open succeeded) AND
// the access mode is O_RDONLY (read-only — we only care about
// reads for the configure-time oracle), emits an openat trace
// line, unless readRecorder leaves it out.
func handleSyscallStop(pid int, st *pidState, w io.Writer, reads *readRecorder, processes *processRecorder) {
	var regs syscall.PtraceRegs
	if err := syscall.PtraceGetRegs(pid, &regs); err != nil {
		// Tracee transient state; toggle and move on.
		st.atEnter = !st.atEnter
		return
	}
	const (
		sysExecve = 59  // amd64 syscall number for execve(2)
		sysOpenat = 257 // amd64 syscall number for openat(2)
	)
	if st.atEnter {
		if processes != nil && regs.Orig_rax != sysExecve {
			processes.call(pid, int32(regs.Orig_rax), [6]uint64{regs.Rdi, regs.Rsi, regs.Rdx, regs.R10, regs.R8, regs.R9})
			if regs.Orig_rax != sysOpenat || regs.Rdx&syscall.O_ACCMODE != syscall.O_RDONLY {
				// Don't stop at the exit.
				return
			}
		}
		switch regs.Orig_rax {
		case sysExecve:
			st.execPath = readCString(pid, uintptr(regs.Rdi), 4096)
			st.execArgv = readArgv(pid, uintptr(regs.Rsi))
			// Snapshot cwd at the moment of the syscall.
			// The new process inherits the cwd the parent
			// had when it called execve; reading after the
			// exec would show the new image's cwd which —
			// usually identical, but recursive make can
			// chdir mid-build, and we want the parent's.
			st.execCwd = readCwd(pid)
			st.execArgv = expandResponseFiles(st.execCwd, st.execArgv)
		case sysOpenat:
			if reads != nil {
				// openat(int dirfd, const char *pathname,
				// int flags, mode_t mode) — pathname in
				// rsi, flags in rdx. Relative paths are
				// made absolute here, as the canonical
				// filter only keeps those: compilers open
				// headers below `-I.` and `-I..` that way.
				path := resolveOpenPath(pid, int32(regs.Rdi), readCString(pid, uintptr(regs.Rsi), 4096))
				reads.create.open(path)
				if names := reads.lists.read(pid, path, regs.Rdx); names != nil {
					reads.recordAll(w, pid, names)
					return
				}
				if !reads.wants(path, regs.Rdx) {
					// Don't stop at the exit.
					return
				}
				st.openPath = path
				st.openFlags = regs.Rdx
				st.openCaptured = true
			}
		}
		st.atEnter = false
		return
	}
	// syscall-exit: emit on success, drop on failure.
	if st.execPath != "" {
		// rax holds the return value on amd64. 0 == success;
		// anything else == errno (negative).
		if int64(regs.Rax) == 0 {
			emitExecve(w, pid, st.execCwd, st.execPath, st.execArgv)
			processes.executed(pid, st)
		}
		st.execPath = ""
		st.execArgv = nil
		st.execCwd = ""
	}
	if st.openCaptured {
		// Successful open returns a non-negative fd; failed
		// open returns -errno (large unsigned when read
		// from rax). int64 cast surfaces the sign.
		ret := int64(regs.Rax)
		if ret >= 0 {
			reads.record(w, pid, st.openPath, st.openFlags, ret)
		}
		st.openPath = ""
		st.openFlags = 0
		st.openCaptured = false
	}
	st.atEnter = true
}

// readCwd resolves /proc/<pid>/cwd to the tracee's current
// working directory. Best-effort: returns "" if the symlink
// can't be read (tracee disappeared, /proc not mounted, etc.).
// Used to disambiguate same-basename .o paths from recursive
// make invocations across SUBDIRS — without cwd, lib/foo.o
// and src/foo.o look identical to the converter.
func readCwd(pid int) string {
	target, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/cwd")
	if err != nil {
		return ""
	}
	return target
}

// atFdcwd stands for the current directory, in place of a file descriptor.
const atFdcwd = -100

// resolveOpenPath makes the pathname of an openat(2) call absolute,
// using the directory that dirfd refers to: the working directory of the
// tracee if it is AT_FDCWD. The pathname is returned as it is if that
// directory can't be determined.
func resolveOpenPath(pid int, dirfd int32, path string) string {
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	dir := openDirectory(pid, dirfd)
	if !filepath.IsAbs(dir) {
		return path
	}
	return filepath.Join(dir, path)
}

// openDirectory returns the path of what a file descriptor of a process refers to.
func openDirectory(pid int, dirfd int32) string {
	if dirfd == atFdcwd {
		return readCwd(pid)
	}
	target, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/%d", pid, dirfd))
	if err != nil {
		return ""
	}
	return target
}

// readMemory reads memory of the tracee at addr, up to the end of the page
// that it is in, as the next one may not exist. Returns the number of bytes.
//
// process_vm_readv(2) does so with a single system call, whereas
// PTRACE_PEEKDATA only returns 8 bytes at a time.
func readMemory(pid int, addr uintptr, buffer []byte) int {
	const sysProcessVMReadv, pageSize = 310, 4096
	size := min(uintptr(len(buffer)), pageSize-addr%pageSize)
	if size == 0 {
		return 0
	}
	local := syscall.Iovec{Base: &buffer[0], Len: uint64(size)}
	remote := struct{ base, length uintptr }{addr, size}
	n, _, errno := syscall.Syscall6(sysProcessVMReadv, uintptr(pid), uintptr(unsafe.Pointer(&local)), 1, uintptr(unsafe.Pointer(&remote)), 1, 0)
	if errno == 0 {
		return int(n)
	}
	m, err := syscall.PtracePeekData(pid, addr, buffer[:size])
	if err != nil {
		return 0
	}
	return m
}

// readCString reads a NUL-terminated string from the tracee's
// memory at addr, capped at maxBytes for safety.
func readCString(pid int, addr uintptr, maxBytes int) string {
	if addr == 0 {
		return ""
	}
	var result []byte
	var buffer [256]byte
	for len(result) < maxBytes {
		n := readMemory(pid, addr+uintptr(len(result)), buffer[:min(len(buffer), maxBytes-len(result))])
		if n == 0 {
			break
		}
		if end := bytes.IndexByte(buffer[:n], 0); end >= 0 {
			return string(append(result, buffer[:end]...))
		}
		result = append(result, buffer[:n]...)
	}
	return string(result)
}

// readArgv reads a NULL-terminated array of char* from the
// tracee at addr, returning each pointer's referenced
// C-string. Capped to stay bounded on malformed memory.
func readArgv(pid int, addr uintptr) []string {
	if addr == 0 {
		return nil
	}
	const maximum = 1 << 17
	var out []string
	var buffer [512]byte
	for len(out) < maximum {
		n := readMemory(pid, addr+uintptr(len(out)*8), buffer[:]) / 8
		if n == 0 {
			break
		}
		for i := range n {
			ptr := uintptr(binary.LittleEndian.Uint64(buffer[i*8:]))
			if ptr == 0 {
				return out
			}
			out = append(out, readCString(pid, ptr, 4096))
		}
	}
	return out
}

// emitExecve writes one strace-compatible execve trace line to
// w. Format:
//
//	1234  cwd:"/build/root/lib"  execve("/usr/bin/cc", [...], 0x0) = 0
//
// The `cwd:"..."  ` prefix between the pid and the `execve(`
// call is a build-tracer extension over strace's plain output
// — captures the tracee's working directory at the moment of
// the syscall, so recursive-make builds (where each subdir
// invocation produces same-basename .o files in different
// dirs) disambiguate at correlation time. cwd is omitted when
// /proc/<pid>/cwd couldn't be read; convert-element-trace'
// parser tolerates both forms.
//
// Strings are quoted via straceQuote to escape control chars
// and embedded quotes the same way strace does. The trailing
// `0x0` is a placeholder for the envp argument (which strace
// renders as a real address); convert-element-trace'
// parser doesn't care about it.
func emitExecve(w io.Writer, pid int, cwd, path string, argv []string) {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%d  ", pid)
	if cwd != "" {
		b.WriteString("cwd:")
		straceQuote(&b, cwd)
		b.WriteString("  ")
	}
	b.WriteString("execve(")
	straceQuote(&b, path)
	b.WriteString(", [")
	for i, a := range argv {
		if i > 0 {
			b.WriteString(", ")
		}
		straceQuote(&b, a)
	}
	b.WriteString("], 0x0) = 0\n")
	_, _ = w.Write(b.Bytes())
}

// emitOpenat writes one strace-compatible openat trace line to
// w. Format:
//
//	1234  openat(AT_FDCWD, "/path", O_RDONLY|O_CLOEXEC) = 3
//
// Flags are rendered as a small subset of strace's flag-name
// decoding (the only ones glibc routinely passes for read-mode
// opens). canonicalize doesn't depend on the exact flag names —
// it filters by path against --source-root and strips the
// `= <fd>` suffix unconditionally — so the precise spelling
// here is for human readability, not byte stability.
func emitOpenat(w io.Writer, pid int, path string, flags uint64, retFd int64) {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%d  openat(AT_FDCWD, ", pid)
	straceQuote(&b, path)
	b.WriteString(", ")
	b.WriteString(formatOpenFlags(flags))
	fmt.Fprintf(&b, ") = %d\n", retFd)
	_, _ = w.Write(b.Bytes())
}

// formatOpenFlags renders the open(2) flags arg in strace's
// `O_FOO|O_BAR` style. We model only the flags successful
// read-mode opens carry in practice (O_RDONLY, O_CLOEXEC,
// O_NOFOLLOW, O_DIRECTORY); other bits collapse into a hex
// suffix. Stable enough for the canonical-trace shape; we
// never parse this back.
func formatOpenFlags(flags uint64) string {
	parts := []string{"O_RDONLY"}
	const (
		oCloexec   = 0x80000 // O_CLOEXEC
		oNofollow  = 0x20000 // O_NOFOLLOW
		oDirectory = 0x10000 // O_DIRECTORY
		oNonblock  = 0x800   // O_NONBLOCK
	)
	if flags&oCloexec != 0 {
		parts = append(parts, "O_CLOEXEC")
		flags &^= oCloexec
	}
	if flags&oNofollow != 0 {
		parts = append(parts, "O_NOFOLLOW")
		flags &^= oNofollow
	}
	if flags&oDirectory != 0 {
		parts = append(parts, "O_DIRECTORY")
		flags &^= oDirectory
	}
	if flags&oNonblock != 0 {
		parts = append(parts, "O_NONBLOCK")
		flags &^= oNonblock
	}
	flags &^= 3 // O_RDONLY/WRONLY/RDWR already rendered as O_RDONLY
	out := strings.Join(parts, "|")
	if flags != 0 {
		out += fmt.Sprintf("|0x%x", flags)
	}
	return out
}

// straceQuote writes s into w as a strace-compatible quoted
// string: surrounded by double-quotes; \, ", and the
// non-printable ASCII range escaped as \\, \", \xNN.
func straceQuote(w *bytes.Buffer, s string) {
	w.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\\':
			w.WriteString(`\\`)
		case '"':
			w.WriteString(`\"`)
		case '\n':
			w.WriteString(`\n`)
		case '\t':
			w.WriteString(`\t`)
		case '\r':
			w.WriteString(`\r`)
		default:
			if c < 0x20 || c == 0x7f {
				fmt.Fprintf(w, `\x%02x`, c)
			} else {
				w.WriteByte(c)
			}
		}
	}
	w.WriteByte('"')
}
