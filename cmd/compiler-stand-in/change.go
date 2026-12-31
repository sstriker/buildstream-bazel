package main

import (
	"debug/elf"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/units"
)

// changers matches programs that change objects, like inspectors.
var changers = regexp.MustCompile(`^(.+-)?objcopy$`)

// changerOptions are those whose argument is either joined to them, or follows them.
var changerOptions = []string{
	"-j", "--only-section", "-R", "--remove-section", "-K", "--keep-symbol", "-N", "--strip-symbol", "-G", "--keep-global-symbol",
	"-L", "--localize-symbol", "-W", "--weaken-symbol",
}

// changerFlags don't have an argument.
var changerFlags = map[string]bool{
	"-S": true, "--strip-all": true, "-g": true, "--strip-debug": true, "--strip-unneeded": true, "-w": true, "--wildcard": true,
	"-x": true, "--discard-all": true, "-X": true, "--discard-locals": true, "--weaken": true, "-p": true, "--preserve-dates": true,
	"-D": true, "--enable-deterministic-archives": true,
}

// change takes the place of objcopy. If it is to change a placeholder, the output is one as
// well, with a recipe that has it do so with the actual object. These are listed in
// state/changed, as any other use of placeholders isn't supported.
func (s *standIn) change(args []string) error {
	path, err := exec.LookPath(os.Args[0])
	if err != nil {
		return err
	}
	runActual := func() error {
		return syscall.Exec(path+actualSuffix, append([]string{os.Args[0]}, args...), os.Environ())
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	options, operands := parseChange(expandArguments(args))
	if len(operands) != 2 {
		return runActual()
	}
	input, err := s.inspectable(cwd, operands[0])
	if err != nil || input == nil || input.Archive {
		return errors.Join(err, runActual())
	}
	if err := appendLines(s.state("changed"), absolute(cwd, operands[0])); err != nil {
		return err
	}
	if len(options) == 0 {
		return runActual()
	}
	first, err := s.load(input.Recipes[0])
	if err != nil {
		return err
	}
	// It tells which linker and assembler to use.
	s.driver = first.Driver
	machine, err := machineOf(absolute(cwd, operands[0]))
	if err != nil {
		return err
	}
	r := &units.Recipe{Driver: first.Driver, Directory: cwd, Environment: environment(os.Environ()), Partial: true}
	if len(input.Recipes) > 1 {
		// This takes a single one.
		linker, err := s.actual("ld")
		if err != nil {
			return err
		}
		merged := *r
		merged.Linker, merged.Args, merged.Output = linker, []string{"-m", machine, "-r", "-o", "", input.Path}, 4
		merged.Inputs = map[int]*units.Input{5: input}
		content, err := s.store(&merged)
		if err != nil {
			return err
		}
		input = &units.Input{Path: input.Path, Recipes: []string{strings.TrimPrefix(content, units.Marker)}}
	}
	r.Linker, r.Args, r.Output = path, append(options, input.Path, ""), len(options)+1
	r.Inputs = map[int]*units.Input{len(options): input}
	content, err := s.store(r)
	if err != nil {
		return err
	}
	return s.placeObject(machine, strings.TrimPrefix(content, units.Marker), absolute(cwd, operands[1]))
}

// placeObject writes a placeholder of an object.
func (s *standIn) placeObject(machine, recipe, output string) error {
	directory, err := os.MkdirTemp(s.state(), "partial-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(directory)
	object, err := s.markerObject(machine, recipe, directory)
	if err != nil {
		return err
	}
	return errors.Join(removeFile(output), copyProgram(object, output))
}

// parseChange returns the options of objcopy, and the names of files. It returns nothing if
// there are options that this doesn't know.
func parseChange(args []string) (options, operands []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		name, _, joined := strings.Cut(a, "=")
		switch {
		case !strings.HasPrefix(a, "-"):
			operands = append(operands, a)
			continue
		case changerFlags[a]:
		case slices.Contains(changerOptions, a) && i+1 < len(args):
			i++
			options = append(options, a, args[i])
			continue
		case joined && slices.Contains(changerOptions, name):
		case !strings.HasPrefix(a, "--") && len(a) > 2 && slices.Contains(changerOptions, a[:2]):
		default:
			return nil, nil
		}
		options = append(options, a)
	}
	return options, operands
}

// machineOf returns what the linker calls the machine that an object is for.
func machineOf(path string) (string, error) {
	f, err := elf.Open(filepath.Clean(path))
	if err != nil {
		return "", err
	}
	defer f.Close()
	if f.Machine == elf.EM_386 {
		return machine32, nil
	}
	return "elf_x86_64", nil
}
