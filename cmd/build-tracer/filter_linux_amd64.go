//go:build linux && amd64

package main

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

// Stopping at each and every system call makes builds several times slower,
// as all processes have to wait for the one thread that traces them. So have
// a seccomp filter only select the ones that end up in the trace.

const (
	// filterArgv0 is what this program gets invoked as to install the
	// filter, followed by how to select reads, the path of the program
	// to run, and its arguments.
	filterArgv0 = "build-tracer-filter"

	ptraceOTraceSeccomp = 0x80
	ptraceEventSeccomp  = 7

	prSetNoNewPrivs = 38

	seccompRetNotify = 0x7fc00000
	seccompRetTrace  = 0x7ff00000
	seccompRetAllow  = 0x7fff0000
	auditArchX86_64  = 0xc000003e
)

// How to select files that get opened for reading.
const (
	readsIgnored = "ignore"
	// readsStop has these system calls stop, like execve().
	readsStop = "stop"
	// readsNotify sends notifications of them instead, if the kernel is able
	// to. File descriptor 3 is a socket for passing where to receive these.
	readsNotify = "notify"
	// changes is a suffix, for selecting what changes files as well.
	changesSuffix = "+changes"
)

// Do this prior to main(), which is not guaranteed to run on the main thread.
// Other threads don't get the filter, and change their ID when they call
// execve().
func init() {
	if len(os.Args) < 4 || os.Args[0] != filterArgv0 {
		return
	}
	runtime.LockOSThread()
	err := installFilter(os.Args[1])
	if err == nil {
		err = syscall.Exec(os.Args[2], os.Args[3:], os.Environ())
	}
	fmt.Fprintf(os.Stderr, "build-tracer: run %s: %v\n", os.Args[2], err)
	os.Exit(127)
}

func installFilter(reads string) error {
	const socket = 3
	reads, changes := strings.CutSuffix(reads, changesSuffix)
	if reads == readsNotify {
		// Not being interrupted by signals has been supported for less
		// time than anything else that is needed.
		listener, errno := loadFilter(seccompRetNotify, changes, seccompFilterFlagNewListener|seccompFilterFlagWaitKillable)
		if errno == 0 {
			return sendListener(socket, listener)
		}
		syscall.Close(socket)
		reads = readsStop
	}
	action := uint32(seccompRetAllow)
	if reads == readsStop {
		action = seccompRetTrace
	}
	if _, errno := loadFilter(action, changes, 0); errno != 0 {
		return fmt.Errorf("seccomp: %w", errno)
	}
	return nil
}

// loadFilter installs a filter that performs an action when files are opened
// for reading, or also when they get changed. It returns the result of seccomp(2).
func loadFilter(open uint32, changes bool, flags uintptr) (int, syscall.Errno) {
	load := func(offset uint32) syscall.SockFilter {
		return syscall.SockFilter{Code: syscall.BPF_LD | syscall.BPF_W | syscall.BPF_ABS, K: offset}
	}
	ret := func(action uint32) syscall.SockFilter {
		return syscall.SockFilter{Code: syscall.BPF_RET | syscall.BPF_K, K: action}
	}
	unlessEqual := func(value uint32, skip uint8) syscall.SockFilter {
		return syscall.SockFilter{Code: syscall.BPF_JMP | syscall.BPF_JEQ | syscall.BPF_K, Jf: skip, K: value}
	}
	const accessMode = syscall.O_RDONLY | syscall.O_WRONLY | syscall.O_RDWR
	// Offsets are those of struct seccomp_data.
	program := []syscall.SockFilter{
		load(4), // arch
		{Code: syscall.BPF_JMP | syscall.BPF_JEQ | syscall.BPF_K, Jt: 1, K: auditArchX86_64},
		ret(seccompRetAllow),
		load(0), // nr
		unlessEqual(syscall.SYS_EXECVE, 1),
		ret(seccompRetTrace),
	}
	if changes {
		program = append(program, selectChanges(open)...)
	} else {
		program = append(program,
			unlessEqual(syscall.SYS_OPENAT, 4),
			load(32), // args[2]
			syscall.SockFilter{Code: syscall.BPF_ALU | syscall.BPF_AND | syscall.BPF_K, K: accessMode},
			unlessEqual(syscall.O_RDONLY, 1),
			ret(open))
	}
	program = append(program, ret(seccompRetAllow))
	header := syscall.SockFprog{Len: uint16(len(program)), Filter: &program[0]}
	install := func() (int, syscall.Errno) {
		result, _, errno := syscall.RawSyscall(sysSeccomp, seccompSetModeFilter, flags, uintptr(unsafe.Pointer(&header)))
		return int(result), errno
	}
	result, errno := install()
	if errno == syscall.EACCES {
		// Users without privileges have to give up on obtaining them.
		if _, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0); e != 0 {
			return 0, e
		}
		result, errno = install()
	}
	return result, errno
}
