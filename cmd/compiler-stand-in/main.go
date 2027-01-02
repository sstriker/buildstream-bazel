// compiler-stand-in takes the place of the programs that GCC runs, so that the
// build of a project tells what it compiles and links without doing that. What
// it writes instead of an object, library or program is a placeholder, which
// remembers how to create the actual file.
//
// GCC looks for its subprograms in the directories of COMPILER_PATH first, so
// a build with it set to a directory with links called cc1, cc1plus, cc1obj,
// cc1objplus and collect2 to this program uses them. Neither the compiler
// driver nor the project notice: the actual driver still processes all options,
// under any name or path that a build runs it by, and the actual assembler and
// archiver process the placeholders. One set of rules thereby covers all
// languages that GCC compiles like this. Others are simply compiled.
//
// Two things need actual code:
//
//   - Programs that the build runs, like those that generate code. The dynamic
//     loader of placeholders for programs is this program, so running one has it
//     compile what the program consists of, replace the file, and run that.
//   - Tests of what the compiler, the system or a library of the project supports. See isTest.
//
// It takes the place of programs that generate files in addition, for as far as a
// recognizer in internal/recognize tells what these would write. Those have to be
// replaced by a link to it, and renamed to have the extension .actual. The option
// --stand-in-tools lists them. The output isn't valid, but has the #include
// directives that are in the input. So it only does this if some of the sources
// lack their contents, and lists each time that it did in state/stand_ins.
//
// The directory that has this program also has:
//
//	root       a file with the path of the sources
//	install_root   one with the path that the build installs files in
//	programs/  outputs of recipes that something else created already, if any
//	outlines/  objects that just have the same sections and symbols as those, for inspectors
//	ask        exists if this should ask for these, instead of compiling a lot itself
//	narrowed   a list of sources, relative to that, that lack their contents
//	kept       those that would, had an earlier conversion not needed these
//	state/     what this program stores
//
// If it needs one that is listed, it writes that to state/needed_sources and
// fails. If it needs one of kept, that is in state/used_sources. Those that it only looks for headers in are in state/opened. The placeholders that it
// has a recipe change, in the place of objcopy, are in state/changed. If it fails
// to compile a program, state/log and state/failed_links have the messages, and
// the arguments of the linker, one per line. Placeholders for libraries depend
// on a file in state/libraries/ that has the name of their recipe. The option --create-below
// of build-tracer has create-library, which is another link to this program, write the actual
// library there if a program of the build loads it, such as a module for Python or Perl.
//
// It does so with the digests of recipes in state/needed_programs as well, for programs that
// consist of many files, or that are compilers. Those in state/inspected only need an outline.
// If the file stop exists, it then ends the command of Make that it runs for. The list of these
// is state/stopped, while state/not_stopped has what isn't part of any.
// A project that builds a compiler can use that
// for its libraries. GCC runs cc1 and the like from the directory of the option -B, if there
// are any. Such placeholders therefore are never replaced, but do what is described above.
//
// Cargo runs rustc-wrapper if RUSTC_WRAPPER has the path of a link with that name to this
// program. It only compiles build scripts, and what these use. Crates get recipes as well.
//
// Together with build-tracer, this yields the same trace as an actual build. To
// have that list the headers that code uses, this opens those that it may
// include, regardless of any conditions.
package main

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"syscall"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/units"
	"github.com/sstriker/buildstream-bazel/internal/recognize"
)

func main() {
	// This runs for each file, and doesn't live long.
	debug.SetGCPercent(-1)
	if path, err := os.Readlink("/proc/self/exe"); err == nil {
		if s := interpreterOf("/proc/self/exe"); s != nil {
			if name := filepath.Base(os.Args[0]); s.driver != "" && isSubprogram(name) {
				s.program, s.own = name, path
				exitWith(s.run())
			}
			exitWith(s.runPlaceholder(path))
		}
	}
	executable, err := os.Executable()
	if err != nil {
		exitWith(err)
	}
	s := newStandIn(filepath.Dir(executable))
	name := filepath.Base(os.Args[0])
	s.program = name
	if len(os.Args) == 2 && os.Args[1] == "--stand-in-tools" {
		for _, tool := range slices.Sorted(maps.Keys(recognize.StandInTools())) {
			fmt.Println(tool)
		}
		return
	}
	if name == libraryCreator && len(os.Args) == 2 {
		exitWith(s.createLibrary(os.Args[1]))
	}
	if name == testRunner {
		exitWith(s.runTests())
	}
	if name == rustcWrapper {
		exitWith(s.rustc(os.Args[1:]))
	}
	if isInspector(name) {
		exitWith(s.inspect(os.Args[1:]))
	}
	if changers.MatchString(name) {
		exitWith(s.change(os.Args[1:]))
	}
	if _, ok := recognize.StandInTools()[name]; ok {
		exitWith(s.tool(os.Args[1:]))
	}
	exitWith(s.run())
}

// run takes the place of a program that a compiler driver runs.
func (s *standIn) run() error {
	arguments := expandArguments(os.Args[1:])
	if s.program == "collect2" {
		return s.link(arguments)
	}
	return s.compile(arguments)
}

func exitWith(err error) {
	if err == nil {
		os.Exit(0)
	}
	fmt.Fprintf(os.Stderr, "compiler-stand-in: %v\n", err)
	var status *exec.ExitError
	if errors.As(err, &status) && status.ExitCode() > 0 {
		os.Exit(status.ExitCode())
	}
	os.Exit(1)
}

// standIn is an invocation of this program.
type standIn struct {
	// directory is where the program is.
	directory string
	// program is the one that this takes the place of.
	program string
	// root is the path of the sources.
	root string
	// installRoot is that of what the build installs.
	installRoot string
	// narrowed has the files that lack their contents, relative to root. It is
	// only set once it is needed.
	narrowed map[string]bool
	// kept has the ones of which it isn't clear yet whether anything needs the contents.
	kept map[string]bool
	// driver is the compiler driver that runs this.
	driver string
	// own is the path of the program if the project builds that itself.
	own string
	// outlined is whether this creates objects for an inspector that outlines suffice for.
	outlined bool
	// files is what this knows about directories.
	files directories
}

func newStandIn(directory string) *standIn {
	s := &standIn{directory: directory, driver: os.Getenv("COLLECT_GCC")}
	if root, err := os.ReadFile(filepath.Join(directory, "root")); err == nil {
		s.root = filepath.Clean(trimNewline(string(root)))
	}
	if root, err := os.ReadFile(filepath.Join(directory, "install_root")); err == nil {
		s.installRoot = filepath.Clean(trimNewline(string(root)))
	}
	return s
}

// state returns the path of something that this program stores.
func (s *standIn) state(names ...string) string {
	return filepath.Join(append([]string{s.directory, "state"}, names...)...)
}

// runActual replaces this process by the actual program.
func (s *standIn) runActual(args []string) error {
	path, err := s.actual(s.program)
	if err != nil {
		return err
	}
	return syscall.Exec(path, append([]string{path}, args...), os.Environ())
}

// environment returns the variables without those that cause this program to be used.
func environment(variables []string) []string {
	var result []string
	for _, v := range variables {
		if !hasAnyPrefix(v, "COMPILER_PATH=", "COLLECT_") {
			result = append(result, v)
		}
	}
	return result
}

// driverPath returns the path of the compiler driver.
func (s *standIn) driverPath() (string, error) {
	driver, err := exec.LookPath(s.driver)
	if err != nil {
		return "", err
	}
	return filepath.Abs(driver)
}

// actual returns the path of a program that the compiler driver would run.
func (s *standIn) actual(program string) (string, error) {
	if s.own != "" && program == s.program {
		return s.createOwn()
	}
	driver, err := s.driverPath()
	if err != nil {
		return "", err
	}
	output, err := s.cached("program "+program+" of "+driver, func() ([]byte, error) {
		command := exec.Command(driver, "-print-prog-name="+program)
		command.Env = environment(os.Environ())
		return command.Output()
	})
	if err != nil {
		return "", fmt.Errorf("%s -print-prog-name=%s: %w", driver, program, err)
	}
	return exec.LookPath(trimNewline(string(output)))
}

// cached returns the result of a function that yields the same for equal keys.
func (s *standIn) cached(key string, function func() ([]byte, error)) ([]byte, error) {
	path := s.state("cache", units.Digest([]byte(key)))
	if output, err := os.ReadFile(path); err == nil {
		return output, nil
	}
	output, err := function()
	if err != nil {
		return nil, err
	}
	return output, writeAtomically(path, output, 0o644)
}
