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
	// readsAll sends notifications for any way to open a file, except for
	// just writing to it, and has execve() continue. If the kernel isn't able
	// to send notifications, the command doesn't start.
	readsAll = "all"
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
	if reads == readsAll {
		listener, errno := install(selectOpen(), seccompFilterFlagNewListener|seccompFilterFlagWaitKillable)
		if errno != 0 {
			return fmt.Errorf("no notifications of system calls: %w", errno)
		}
		return sendListener(socket, listener)
	}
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

// Instructions of filters. Offsets are those of struct seccomp_data.
func load(offset uint32) syscall.SockFilter {
	return syscall.SockFilter{Code: syscall.BPF_LD | syscall.BPF_W | syscall.BPF_ABS, K: offset}
}

func ret(action uint32) syscall.SockFilter {
	return syscall.SockFilter{Code: syscall.BPF_RET | syscall.BPF_K, K: action}
}

func unlessEqual(value uint32, skip uint8) syscall.SockFilter {
	return syscall.SockFilter{Code: syscall.BPF_JMP | syscall.BPF_JEQ | syscall.BPF_K, Jf: skip, K: value}
}

const accessMode = syscall.O_RDONLY | syscall.O_WRONLY | syscall.O_RDWR

// loadSystemCall loads the number of the system call, for other programs than
// those of 32 bits.
func loadSystemCall() []syscall.SockFilter {
	return []syscall.SockFilter{
		load(4), // arch
		{Code: syscall.BPF_JMP | syscall.BPF_JEQ | syscall.BPF_K, Jt: 1, K: auditArchX86_64},
		ret(seccompRetAllow),
		load(0), // nr
	}
}

// selectOpen returns a filter that sends notifications if files get opened,
// unless that is only for writing.
func selectOpen() []syscall.SockFilter {
	unlessWriting := func(flags uint32) []syscall.SockFilter {
		return []syscall.SockFilter{
			load(flags),
			{Code: syscall.BPF_ALU | syscall.BPF_AND | syscall.BPF_K, K: accessMode},
			unlessEqual(syscall.O_WRONLY, 1),
			ret(seccompRetAllow),
			ret(seccompRetNotify),
		}
	}
	program := append(loadSystemCall(), unlessEqual(sysOpenat2, 1), ret(seccompRetNotify))
	program = append(append(program, unlessEqual(syscall.SYS_OPENAT, 5)), unlessWriting(32)...) // args[2]
	program = append(append(program, unlessEqual(syscall.SYS_OPEN, 5)), unlessWriting(24)...)   // args[1]
	return append(program, ret(seccompRetAllow))
}

// loadFilter installs a filter that performs an action when files are opened
// for reading, or also when they get changed. It returns the result of seccomp(2).
func loadFilter(open uint32, changes bool, flags uintptr) (int, syscall.Errno) {
	program := append(loadSystemCall(),
		unlessEqual(syscall.SYS_EXECVE, 1),
		ret(seccompRetTrace),
	)
	// See readLists.
	program = append(program,
		unlessEqual(syscall.SYS_OPENAT, 5),
		load(32), // args[2]
		syscall.SockFilter{Code: syscall.BPF_ALU | syscall.BPF_AND | syscall.BPF_K, K: accessMode | syscall.O_DSYNC},
		unlessEqual(syscall.O_RDONLY|syscall.O_DSYNC, 1),
		ret(seccompRetAllow),
		load(0), // nr
	)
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
	return install(append(program, ret(seccompRetAllow)), flags)
}

// install has the kernel use a filter, and returns the result of seccomp(2).
func install(program []syscall.SockFilter, flags uintptr) (int, syscall.Errno) {
	header := syscall.SockFprog{Len: uint16(len(program)), Filter: &program[0]}
	set := func() (int, syscall.Errno) {
		result, _, errno := syscall.RawSyscall(sysSeccomp, seccompSetModeFilter, flags, uintptr(unsafe.Pointer(&header)))
		return int(result), errno
	}
	result, errno := set()
	if errno == syscall.EACCES {
		// Users without privileges have to give up on obtaining them.
		if _, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0); e != 0 {
			return 0, e
		}
		result, errno = set()
	}
	return result, errno
}
