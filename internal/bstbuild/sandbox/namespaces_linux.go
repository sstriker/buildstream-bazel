package sandbox

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"unsafe"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
)

// Go can't run code between fork() and execve(). So a sandbox starts with this
// program under another name, which then replaces itself with the command.
const enterName = "enter-sandbox"

// configurationFile is the descriptor from which it reads what to do.
const configurationFile = 3

type configuration struct {
	Root      string
	Binds     map[string]string
	Directory string
	Arguments []string
}

func init() {
	if len(os.Args) == 1 && os.Args[0] == enterName {
		// Filters for system calls apply to a thread, which execve() keeps.
		runtime.LockOSThread()
		if err := enter(); err != nil {
			fmt.Fprintln(os.Stderr, "Failed to enter the sandbox:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
}

// enter makes a directory the root of this process, which already is the root
// user of a new namespace, and runs the command if there is one.
func enter() error {
	var c configuration
	file := os.NewFile(configurationFile, "configuration")
	if err := json.NewDecoder(file).Decode(&c); err != nil {
		return err
	}
	file.Close()
	// Some elements, such as CMake, store the name in what they install.
	if err := syscall.Sethostname([]byte("localhost")); err != nil {
		return fmt.Errorf("sethostname: %w", err)
	}
	if err := syscall.Mount("none", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("mount /: %w", err)
	}
	// One can be below another, so mount that first.
	sources := slices.SortedFunc(maps.Keys(c.Binds), func(a, b string) int { return cmp.Compare(c.Binds[a], c.Binds[b]) })
	for _, source := range sources {
		target := c.Binds[source]
		if err := syscall.Mount(source, c.Root+target, "", syscall.MS_BIND|syscall.MS_REC, ""); err != nil {
			return fmt.Errorf("mount %s: %w", target, err)
		}
	}
	if err := syscall.Chroot(c.Root); err != nil {
		return fmt.Errorf("chroot: %w", err)
	}
	if err := os.Chdir(c.Directory); err != nil {
		return err
	}
	if err := ignoreChown(); err != nil {
		return fmt.Errorf("prctl: %w", err)
	}
	if len(c.Arguments) == 0 {
		return nil
	}
	return fmt.Errorf("%s: %w", c.Arguments[0], syscall.Exec(c.Arguments[0], c.Arguments, os.Environ()))
}

const (
	seccompReturnAllow = 0x7fff0000
	seccompReturnErrno = 0x00050000
	bpfLoad            = syscall.BPF_LD | syscall.BPF_W | syscall.BPF_ABS
	bpfJumpIfEqual     = syscall.BPF_JMP | syscall.BPF_JEQ | syscall.BPF_K
	bpfReturn          = syscall.BPF_RET | syscall.BPF_K
	offsetNumber       = 0
	offsetArchitecture = 4
	secureModeFilter   = 2
)

var chownSystemCalls = []struct {
	architecture uint32
	calls        []uint32
}{
	// AUDIT_ARCH_X86_64: chown, fchown, lchown, fchownat
	{0xc000003e, []uint32{92, 93, 94, 260}},
	// AUDIT_ARCH_I386: the same, of which three have variants for 16-bit IDs
	{0x40000003, []uint32{212, 207, 198, 298, 182, 95, 16}},
}

// ignoreChown makes changing the owner of files a successful no-op, like proot
// does.
//
// Programs like tar do so if they run as root. The file system that workers run
// actions in refuses it, even if the owner remains the same.
func ignoreChown() error {
	var program []syscall.SockFilter
	add := func(code uint16, ifTrue, ifFalse int, k uint32) {
		program = append(program, syscall.SockFilter{Code: code, Jt: uint8(ifTrue), Jf: uint8(ifFalse), K: k})
	}
	for _, a := range chownSystemCalls {
		add(bpfLoad, 0, 0, offsetArchitecture)
		add(bpfJumpIfEqual, 0, len(a.calls)+3, a.architecture)
		add(bpfLoad, 0, 0, offsetNumber)
		for i, call := range a.calls {
			add(bpfJumpIfEqual, len(a.calls)-i, 0, call)
		}
		add(bpfReturn, 0, 0, seccompReturnAllow)
		add(bpfReturn, 0, 0, seccompReturnErrno)
	}
	add(bpfReturn, 0, 0, seccompReturnAllow)
	header := syscall.SockFprog{Len: uint16(len(program)), Filter: &program[0]}
	_, _, number := syscall.RawSyscall(syscall.SYS_PRCTL, syscall.PR_SET_SECCOMP, secureModeFilter, uintptr(unsafe.Pointer(&header)))
	runtime.KeepAlive(program)
	if number != 0 {
		return number
	}
	return nil
}

func start(c Command) error {
	reader, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	defer reader.Close()
	written := make(chan error, 1)
	go func() {
		err := json.NewEncoder(writer).Encode(configuration{c.Root, c.Binds, c.Directory, c.Arguments})
		writer.Close()
		written <- err
	}()
	cmd := &exec.Cmd{
		Path: "/proc/self/exe", Args: []string{enterName}, Env: environment(c.Environment),
		ExtraFiles: []*os.File{reader},
		SysProcAttr: &syscall.SysProcAttr{
			Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS | syscall.CLONE_NEWUTS,
			UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Geteuid(), Size: 1}},
			GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getegid(), Size: 1}},
		},
	}
	err = run(cmd, c)
	// Unblocks the goroutine if the process didn't get to read it.
	reader.Close()
	if writeErr := <-written; err == nil {
		err = writeErr
	}
	return err
}

// Available returns whether the worker permits all that Run needs.
var Available = sync.OnceValue(func() bool {
	return start(Command{Root: "/", Directory: "/"}) == nil
})

// Run runs a command in a sandbox.
func Run(c Command) error {
	for _, target := range c.Binds {
		full := c.Root + target
		if !artifact.IsDirectory(full) {
			if err := os.Mkdir(full, 0o755); err != nil {
				return err
			}
			// Mount points are not part of what gets built.
			defer os.Remove(full)
		}
	}
	return start(c)
}
