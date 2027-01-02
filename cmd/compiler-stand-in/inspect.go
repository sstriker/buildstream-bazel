package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/units"
)

// inspectors matches programs that tell what is in objects. Names of those for another
// machine start with that. The one of GCC runs the actual one.
var inspectors = regexp.MustCompile(`^(.+-)?(nm|objdump|readelf)$`)

func isInspector(name string) bool {
	return inspectors.MatchString(name) && !strings.HasSuffix(name, "gcc-nm")
}

// inspect takes the place of a program that tells what is in objects, for a build that does
// something with that. Other than placeholders these have symbols, for example. If something
// else can compile them, this asks for that, and until then tells what is in placeholders.
//
// That's not for what consists of several, like programs. Builds check these, but
// hardly do anything else with it.
func (s *standIn) inspect(args []string) error {
	path, err := exec.LookPath(os.Args[0])
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	// These are by the index of the argument.
	inspected := map[int]*units.Input{}
	var recipes []string
	for i, a := range args {
		used, err := s.inspectable(cwd, a)
		if err != nil {
			return err
		}
		if used != nil {
			inspected[i] = used
			recipes = append(recipes, used.AllRecipes()...)
		}
	}
	runActual := func() error {
		return syscall.Exec(path+actualSuffix, append([]string{os.Args[0]}, args...), os.Environ())
	}
	if len(recipes) == 0 {
		return runActual()
	}
	s.outlined = outlinesSuffice(filepath.Base(os.Args[0]), args)
	if s.asks() {
		missing, err := s.notGiven(recipes)
		if err != nil {
			return err
		}
		if len(missing) > 0 {
			list := "needed_programs"
			if s.outlined {
				list = "inspected"
			}
			return errors.Join(appendLines(s.state(list), missing...), runActual())
		}
	}
	if err := s.compileFor(recipes...); err != nil {
		return errors.Join(err, appendLines(s.state("log"), err.Error()))
	}
	first, err := s.load(recipes[0])
	if err != nil {
		return err
	}
	// It tells which archiver to use.
	s.driver = first.Driver
	directory, err := os.MkdirTemp(s.state(), "inspected-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(directory)
	var actual, originals []string
	for i, a := range args {
		if inspected[i] == nil {
			actual = append(actual, a)
			continue
		}
		paths, err := s.inputFiles(inspected[i])
		if err != nil {
			return err
		}
		if inspected[i].Archive {
			// Archives with the same members share a file, and the output should tell these apart.
			link := filepath.Join(directory, fmt.Sprintf("%d.a", i))
			if err := os.Symlink(paths[0], link); err != nil {
				return err
			}
			paths[0] = link
		}
		actual = append(actual, paths...)
		for _, p := range paths {
			originals = append(originals, p, a)
		}
	}
	command := exec.Command(path+actualSuffix, actual...)
	command.Args[0] = os.Args[0]
	command.Stdin, command.Stderr = os.Stdin, os.Stderr
	output, err := command.Output()
	_, writeErr := strings.NewReplacer(originals...).WriteString(os.Stdout, string(output))
	return errors.Join(err, writeErr)
}

// notGiven returns the recipes that something else didn't create the output of.
func (s *standIn) notGiven(recipes []string) ([]string, error) {
	var result []string
	for _, name := range recipes {
		r, err := s.load(name)
		if err != nil {
			return nil, err
		}
		if s.given(name, r) == "" {
			result = append(result, name)
		}
	}
	return result, nil
}

// outlineOptions has options that tell which sections and symbols there are, for each program.
// Some of these also tell where these are, but that isn't of much use for objects.
var outlineOptions = map[string]struct {
	short string
	long  []string
}{
	"nm": {"ABCPgopu", []string{
		"--defined-only", "--demangle", "--extern-only", "--format=bsd", "--format=posix", "--no-sort", "--portability", "--print-file-name", "--undefined-only",
	}},
	"objdump": {"afhw", []string{"--archive-headers", "--file-headers", "--headers", "--section-headers", "--wide"}},
	"readelf": {"SWs", []string{"--section-headers", "--sections", "--symbols", "--syms", "--wide"}},
}

// outlinesSuffice is whether an inspector tells no more than what is in outlines.
func outlinesSuffice(name string, args []string) bool {
	options := outlineOptions[inspectors.FindStringSubmatch(name)[2]]
	return !slices.ContainsFunc(args, func(a string) bool {
		switch {
		case strings.HasPrefix(a, "--"):
			return !slices.Contains(options.long, a)
		case strings.HasPrefix(a, "-"):
			return strings.Trim(a[1:], options.short) != ""
		}
		return strings.HasPrefix(a, "@")
	})
}

// inspectable returns what an argument consists of, or nil if it isn't the name of a file with
// placeholders of objects.
func (s *standIn) inspectable(cwd, argument string) (*units.Input, error) {
	path := absolute(cwd, argument)
	if strings.HasPrefix(argument, "-") || !s.isBuilt(path) {
		return nil, nil
	}
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if !units.IsArchive(data) && !units.Markers.Match(data) {
		return nil, nil
	}
	described, err := units.Describe(path, data, s.storeContents)
	if err != nil {
		// The actual one has a message for this.
		return nil, nil
	}
	recipes := described.AllRecipes()
	if len(recipes) == 0 || slices.ContainsFunc(recipes, func(name string) bool {
		r, err := s.load(name)
		return err != nil || r.Compiler == "" && !r.Partial
	}) {
		return nil, nil
	}
	return described, nil
}
