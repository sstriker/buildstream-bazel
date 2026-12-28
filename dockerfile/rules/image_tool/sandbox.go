package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unsafe"
)

// Operations that this program runs itself with, in new namespaces. Go can't
// create user namespaces for a process that is running.
const (
	enterCompiler = "enter-compiler"
	enterSandbox  = "enter-sandbox"
)

// inNamespaces returns a command that runs this program as root of a user
// namespace. Files that it creates belong to the user that this runs as.
func inNamespaces(flags uintptr, arguments ...string) *exec.Cmd {
	c := exec.Command("/proc/self/exe", arguments...)
	c.Args[0] = "image-tool"
	c.Stderr = os.Stderr
	c.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS | flags,
		UidMappings: []syscall.SysProcIDMap{{HostID: os.Geteuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{HostID: os.Getegid(), Size: 1}},
		// If this stops, so should the command.
		Pdeathsig: syscall.SIGKILL,
	}
	return c
}

func mount(source, target, kind string, flags uintptr, data string) error {
	if err := syscall.Mount(source, target, kind, flags, data); err != nil {
		return fmt.Errorf("can't mount %s at %s: %w", source, target, err)
	}
	return nil
}

func bind(source, target string) error {
	return mount(source, target, "", syscall.MS_BIND|syscall.MS_REC, "")
}

func makePrivate() error { return mount("none", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, "") }

// step is what a RUN instruction does.
type step struct {
	Args      []string `json:"args"`
	Directory string   `json:"directory"`
	Env       []string `json:"env"`
	Temporary []string `json:"temporary"`
	User      string   `json:"user"`
}

// machine runs commands one after another in the same file system.
type machine struct {
	Binds map[string]string `json:"binds"`
	Lower []string          `json:"lower"`
	Root  string            `json:"root"`
	Upper string            `json:"upper"`
	Work  string            `json:"work"`
	Step  step              `json:"step"`

	output *os.File
}

// newMachine returns one whose files are those of directories, of which the first
// has precedence. The directory for its own files needs to be empty.
func newMachine(directory string, lower []string, binds map[string]string, temporary []string) (*machine, error) {
	m := &machine{
		Binds:  map[string]string{"/dev": "/dev", "/proc": "/proc"},
		Root:   directory + "/root",
		Upper:  directory + "/upper",
		Work:   directory + "/work",
		output: os.Stderr,
	}
	maps.Copy(m.Binds, binds)
	for i, target := range temporary {
		m.Binds[target] = fmt.Sprintf("%s/temporary-%d", directory, i)
		if err := os.Mkdir(m.Binds[target], 0o755); err != nil {
			return nil, err
		}
	}
	// Mount points would otherwise be part of what commands create.
	mounts := directory + "/mounts"
	m.Lower = append([]string{mounts}, lower...)
	directories := []string{m.Root, m.Upper, m.Work, mounts}
	for target := range m.Binds {
		directories = append(directories, filepath.Join(mounts, target))
	}
	for _, d := range directories {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	return m, nil
}

const maximumLog = 300

// run returns an exec.ExitError if the command fails.
func (m *machine) run(s step) error {
	script := s.Args[len(s.Args)-1]
	if len(script) > maximumLog {
		script = script[:maximumLog] + "..."
	}
	fmt.Fprintln(os.Stderr, "+", script)
	m.Step = s
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	c := inNamespaces(syscall.CLONE_NEWUTS|syscall.CLONE_NEWIPC|syscall.CLONE_NEWNET, enterSandbox, string(data))
	c.Stdout = m.output
	return c.Run()
}

func inSandbox(data string) error {
	m := &machine{}
	if err := json.Unmarshal([]byte(data), m); err != nil {
		return err
	}
	// Programs can store the name in what they create.
	if err := syscall.Sethostname([]byte("localhost")); err != nil {
		return err
	}
	if err := makePrivate(); err != nil {
		return err
	}
	// Unlike the ones for root, attributes that start with user are accessible.
	overlay := fmt.Sprintf("lowerdir=%s,upperdir=%s,workdir=%s,userxattr", strings.Join(m.Lower, ":"), m.Upper, m.Work)
	if err := mount("overlay", m.Root, "overlay", syscall.MS_NOSUID|syscall.MS_NODEV, overlay); err != nil {
		return err
	}
	for _, target := range slices.Sorted(maps.Keys(m.Binds)) {
		if err := bind(m.Binds[target], m.Root+target); err != nil {
			return err
		}
	}
	directory := m.Step.Directory
	if directory == "" {
		directory = "/"
	}
	environment := slices.Clone(m.Step.Env)
	if !slices.ContainsFunc(environment, func(e string) bool { return strings.HasPrefix(e, "HOME=") }) {
		environment = append(environment, "HOME=/root")
	}
	if err := changeRoot(m.Root, directory); err != nil {
		return err
	}
	if err := ignoreChown(); err != nil {
		return err
	}
	return execute(m.Step.Args, environment)
}

func changeRoot(root, directory string) error {
	if err := syscall.Chroot(root); err != nil {
		return fmt.Errorf("can't make %s the root directory: %w", root, err)
	}
	return os.Chdir(directory)
}

// execute replaces this program.
func execute(arguments, environment []string) error {
	for _, e := range environment {
		if value, ok := strings.CutPrefix(e, "PATH="); ok {
			if err := os.Setenv("PATH", value); err != nil {
				return err
			}
		}
	}
	program, err := exec.LookPath(arguments[0])
	if err != nil && !errors.Is(err, exec.ErrDot) {
		return err
	}
	return fmt.Errorf("can't run %s: %w", program, syscall.Exec(program, arguments, environment))
}

// Constants of <linux/seccomp.h>, <linux/filter.h> and <linux/audit.h>.
const (
	setSeccomp        = 22
	seccompModeFilter = 2
	seccompAllow      = 0x7fff0000
	seccompReturnZero = 0x00050000
	bpfLoad           = 0x20
	bpfJumpIfEqual    = 0x15
	bpfReturn         = 0x06

	offsetOfNumber       = 0
	offsetOfArchitecture = 4
)

// chownCalls are the system calls that change owners, by architecture.
var chownCalls = []struct {
	architecture uint32
	numbers      []uint32
}{
	// AUDIT_ARCH_X86_64: chown, fchown, lchown, fchownat
	{0xc000003e, []uint32{92, 93, 94, 260}},
	// AUDIT_ARCH_I386: the same, of which three have variants for 16-bit IDs
	{0x40000003, []uint32{212, 207, 198, 298, 182, 95, 16}},
	// AUDIT_ARCH_AARCH64: fchownat, fchown
	{0xc00000b7, []uint32{54, 55}},
}

// ignoreChown makes changing the owner of files do nothing successfully, for this
// thread and what it executes. Programs like tar and dpkg do so if they run as
// root, but the namespace only has a single user.
func ignoreChown() error {
	var program []syscall.SockFilter
	for _, c := range chownCalls {
		count := len(c.numbers)
		program = append(program,
			syscall.SockFilter{Code: bpfLoad, K: offsetOfArchitecture},
			syscall.SockFilter{Code: bpfJumpIfEqual, Jf: uint8(count + 3), K: c.architecture},
			syscall.SockFilter{Code: bpfLoad, K: offsetOfNumber})
		for i, number := range c.numbers {
			program = append(program, syscall.SockFilter{Code: bpfJumpIfEqual, Jt: uint8(count - i), K: number})
		}
		program = append(program,
			syscall.SockFilter{Code: bpfReturn, K: seccompAllow},
			syscall.SockFilter{Code: bpfReturn, K: seccompReturnZero})
	}
	program = append(program, syscall.SockFilter{Code: bpfReturn, K: seccompAllow})
	filter := syscall.SockFprog{Len: uint16(len(program)), Filter: &program[0]}
	if _, _, number := syscall.RawSyscall(syscall.SYS_PRCTL, setSeccomp, seccompModeFilter, uintptr(unsafe.Pointer(&filter))); number != 0 {
		return fmt.Errorf("can't ignore changes of owners: %w", number)
	}
	return nil
}

// systemDirectories are those that compilers need as they are in the image.
var systemDirectories = []string{"bin", "etc", "lib", "lib32", "lib64", "libx32", "opt", "sbin", "usr", "var"}

// runCompiler runs a program of an image on files that aren't in it. It sees the
// system directories of the image, and all others as they are, so that the paths
// of what it reads and writes remain the same.
func runCompiler(arguments []string) error {
	c := inNamespaces(0, append([]string{enterCompiler}, arguments...)...)
	c.Stdin, c.Stdout = os.Stdin, os.Stdout
	return c.Run()
}

func inCompiler(arguments []string) error {
	root, err := filepath.EvalSymlinks(arguments[0])
	if err != nil {
		return err
	}
	if root, err = filepath.Abs(root); err != nil {
		return err
	}
	directory, err := os.Getwd()
	if err != nil {
		return err
	}
	if slices.Contains(systemDirectories, strings.Split(directory, "/")[1]) {
		return fmt.Errorf("can't use the compiler of an image in %s", directory)
	}
	var environment []string
	if err := readJSON(filepath.Join(filepath.Dir(root), "environment.json"), &environment); err != nil {
		return err
	}
	links := map[string]string{}
	if err := readJSON(filepath.Join(filepath.Dir(root), "links.json"), &links); err != nil {
		return err
	}
	if err := makePrivate(); err != nil {
		return err
	}
	if err := combine(root, links); err != nil {
		return err
	}
	if err := changeRoot(root, directory); err != nil {
		return err
	}
	return execute(arguments[1:], append(os.Environ(), environment...))
}

// combine mounts directories of the image and of this system at the root.
func combine(root string, links map[string]string) error {
	sources := map[string]string{}
	entries, err := os.ReadDir("/")
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() && !slices.Contains(systemDirectories, e.Name()) {
			sources[e.Name()] = "/" + e.Name()
		}
	}
	// What gets mounted at the root hides the files of the image. These remain
	// accessible by descriptor, so this doesn't need another directory.
	image, err := os.Open(root)
	if err != nil {
		return err
	}
	defer image.Close()
	if entries, err = os.ReadDir(root); err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() && sources[e.Name()] == "" {
			sources[e.Name()] = fmt.Sprintf("/proc/self/fd/%d/%s", image.Fd(), e.Name())
		}
	}
	if err := mount("tmpfs", root, "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV, ""); err != nil {
		return err
	}
	for name, source := range sources {
		target := filepath.Join(root, name)
		if err := os.Mkdir(target, 0o755); err != nil {
			return err
		}
		if err := bind(source, target); err != nil {
			return err
		}
	}
	for name, target := range links {
		if !strings.Contains(name, "/") && sources[name] == "" {
			if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
				return err
			}
		}
	}
	return nil
}
