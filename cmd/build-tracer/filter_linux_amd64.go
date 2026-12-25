//go:build linux && amd64

package main

import (
	"fmt"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

// Stopping at each and every system call makes builds several times slower,
// as all processes have to wait for the one thread that traces them. So have
// a seccomp filter only select the ones that end up in the trace.

const (
	// filterArgv0 is what this program gets invoked as to install the
	// filter, followed by whether to select reads, the path of the program
	// to run, and its arguments.
	filterArgv0 = "build-tracer-filter"

	ptraceOTraceSeccomp = 0x80
	ptraceEventSeccomp  = 7

	prSetSeccomp      = 22
	prSetNoNewPrivs   = 38
	seccompModeFilter = 2

	seccompRetTrace = 0x7ff00000
	seccompRetAllow = 0x7fff0000
	auditArchX86_64 = 0xc000003e
)

// Do this prior to main(), which is not guaranteed to run on the main thread.
// Other threads don't get the filter, and change their ID when they call
// execve().
func init() {
	if len(os.Args) < 4 || os.Args[0] != filterArgv0 {
		return
	}
	runtime.LockOSThread()
	err := installFilter(os.Args[1] == "true")
	if err == nil {
		err = syscall.Exec(os.Args[2], os.Args[3:], os.Environ())
	}
	fmt.Fprintf(os.Stderr, "build-tracer: run %s: %v\n", os.Args[2], err)
	os.Exit(127)
}

func installFilter(captureReads bool) error {
	load := func(offset uint32) syscall.SockFilter {
		return syscall.SockFilter{Code: syscall.BPF_LD | syscall.BPF_W | syscall.BPF_ABS, K: offset}
	}
	ret := func(action uint32) syscall.SockFilter {
		return syscall.SockFilter{Code: syscall.BPF_RET | syscall.BPF_K, K: action}
	}
	unlessEqual := func(value uint32, skip uint8) syscall.SockFilter {
		return syscall.SockFilter{Code: syscall.BPF_JMP | syscall.BPF_JEQ | syscall.BPF_K, Jf: skip, K: value}
	}
	// Offsets are those of struct seccomp_data.
	program := []syscall.SockFilter{
		load(4), // arch
		unlessEqual(auditArchX86_64, 5),
		load(0), // nr
		unlessEqual(syscall.SYS_EXECVE, 1),
		ret(seccompRetTrace),
		unlessEqual(syscall.SYS_OPENAT, 1),
		ret(seccompRetTrace),
		ret(seccompRetAllow),
	}
	if !captureReads {
		program[6] = ret(seccompRetAllow)
	}
	header := syscall.SockFprog{Len: uint16(len(program)), Filter: &program[0]}
	install := func() syscall.Errno {
		_, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prSetSeccomp, seccompModeFilter, uintptr(unsafe.Pointer(&header)))
		return errno
	}
	errno := install()
	if errno == syscall.EACCES {
		// Users without privileges have to give up on obtaining them.
		if _, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0); e != 0 {
			return fmt.Errorf("PR_SET_NO_NEW_PRIVS: %w", e)
		}
		errno = install()
	}
	if errno != 0 {
		return fmt.Errorf("PR_SET_SECCOMP: %w", errno)
	}
	return nil
}
