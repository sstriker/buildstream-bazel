package main

import (
	"bytes"
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/units"
)

// noRecipe is what templates have in the place of the digest of an actual recipe.
const noRecipe = "00000000000000000000000000000000"

// libraryCreator is the name to run this program by, with a path from placeholders.
const libraryCreator = "create-library"

// fillTemplate returns a placeholder for a recipe.
func fillTemplate(template []byte, recipe string) []byte {
	return bytes.ReplaceAll(template, []byte(noRecipe), []byte(recipe))
}

// createLibrary writes the actual library that a placeholder is for. Programs that load the
// placeholder thereby find what they look for, as they do with any library that uses others.
// It does the same for what the linker describes its output in, see placeMap.
func (s *standIn) createLibrary(path string) error {
	name := filepath.Base(path)
	err := s.askFor(name, maximumCompilations)
	if err == nil {
		err = s.compileFor(name)
	}
	var actual string
	if err == nil {
		actual, err = s.create(name)
	}
	if err != nil {
		return errors.Join(err, appendLines(s.state("log"), err.Error()))
	}
	if info, err := os.Stat(path); err == nil {
		// It is a map, that Make may compare the time of with others.
		data, err := os.ReadFile(actual)
		return errors.Join(err, os.WriteFile(path, data, 0o644), os.Chtimes(path, info.ModTime(), info.ModTime()))
	}
	temporary := fmt.Sprintf("%s.%d", path, os.Getpid())
	return errors.Join(copyProgram(actual, temporary), os.Rename(temporary, path))
}

// Where programs get loaded. It should differ from where this one is.
const programAddress = "0x70000000"

// template returns a placeholder for a program or shared library.
//
// These are actual ones, as builds process them in ways that require it, like
// by strip. The loader of programs is this program. Libraries need another
// one, see createLibrary.
//
// They have the directories to search for libraries, as builds change these.
func (s *standIn) template(l *invocation) ([]byte, error) {
	return s.cached(fmt.Sprintf("template %t %q %q", l.shared, l.soname, l.search), func() ([]byte, error) {
		assembler, err := s.actual("as")
		if err != nil {
			return nil, err
		}
		linker, err := s.actual("ld")
		if err != nil {
			return nil, err
		}
		directory, err := os.MkdirTemp(s.state(), "template-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(directory)
		code := placeholderCode(units.Marker+noRecipe) + ".text\n.globl _start\n_start: hlt\n"
		args := []string{linker, "-o", "output"}
		isDynamic := l.shared || slices.Contains(l.search, "-rpath")
		loader := filepath.Join(s.directory, "stand-in")
		if isDynamic {
			library := s.state("libraries", noRecipe)
			if err := os.WriteFile(filepath.Join(directory, "loaded.s"), []byte(".section .note.GNU-stack,\"\",@progbits\n"), 0o644); err != nil {
				return nil, err
			}
			for _, command := range [][]string{
				{assembler, "--64", "-o", "loaded.o", "loaded.s"},
				{linker, "-shared", "-soname", library, "-o", "loaded.so", "loaded.o"},
			} {
				if output, err := runTool(directory, nil, command...); err != nil {
					return nil, fmt.Errorf("%w: %s", err, output)
				}
			}
			args = append(append(args, "--no-as-needed", "loaded.so"), l.search...)
		}
		if l.shared {
			args = append(args, "-shared")
			if l.soname != "" {
				args = append(args, "-soname", l.soname)
			}
		} else {
			args = append(args, "-Ttext-segment="+programAddress, "-dynamic-linker", loader)
		}
		if !isDynamic {
			// The linker only adds it to ones that use libraries.
			code += fmt.Sprintf(".section .interp,\"a\",@progbits\n.asciz %q\n", loader)
		}
		if err := os.WriteFile(filepath.Join(directory, "code.s"), []byte(code), 0o644); err != nil {
			return nil, err
		}
		for _, command := range [][]string{{assembler, "--64", "-o", "code.o", "code.s"}, append(args, "code.o")} {
			if output, err := runTool(directory, nil, command...); err != nil {
				return nil, fmt.Errorf("%w: %s", err, output)
			}
		}
		return os.ReadFile(filepath.Join(directory, "output"))
	})
}

// placeholderCode returns assembly code that refers to a recipe. The section with that is an
// allocated one, as strip retains these.
func placeholderCode(content string) string {
	return fmt.Sprintf("\t.section\t"+units.PlaceholderSection+",\"a\",@progbits\n\t.asciz\t%q\n"+units.RemovableSections+"\t.section\t.note.GNU-stack,\"\",@progbits\n", content)
}

// runTool runs a program, and returns all that it writes.
func runTool(directory string, environment []string, command ...string) ([]byte, error) {
	run := exec.Command(command[0], command[1:]...)
	run.Dir, run.Env = directory, environment
	if environment == nil {
		run.Env = []string{}
	}
	return run.CombinedOutput()
}

// interpreterOf returns this program, given a program that it is the loader of.
func interpreterOf(path string) *standIn {
	f, err := elf.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	for _, p := range f.Progs {
		if p.Type != elf.PT_INTERP {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(p.Open(), 4096))
		if err != nil {
			return nil
		}
		loader := strings.TrimRight(string(data), "\x00")
		if filepath.Base(loader) != "stand-in" {
			return nil
		}
		return newStandIn(filepath.Dir(loader))
	}
	return nil
}
