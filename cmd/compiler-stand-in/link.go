package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// input is a file that the linker uses. Builds may change or delete it later on,
// so this has what it consists of.
type input struct {
	// Path is that of the file. It is the only field for those of the system.
	Path string `json:"path"`
	// Recipes are the digests of those of a placeholder. An object that consists
	// of others has several.
	Recipes []string `json:"recipes,omitempty"`
	// Members are what an archive consists of.
	Members []*input `json:"members,omitempty"`
	Archive bool     `json:"archive,omitempty"`
	// Contents is the digest of the contents of any other file.
	Contents string `json:"contents,omitempty"`
}

// invocation is one of the linker.
type invocation struct {
	args []string
	// output is the index of the path to write to, or -1.
	output int
	shared bool
	// partial is whether the output is an object.
	partial bool
	soname  string
	// files has the paths of inputs, by index.
	files map[int]string
	// maps are files that the linker describes the output in.
	maps []string
	// missing has the libraries that don't exist.
	missing []string
}

// linkerOptions are those that are followed by another argument.
var linkerOptions = map[string]bool{
	"-A": true, "-a": true, "-b": true, "-c": true, "-e": true, "-F": true, "-f": true, "-G": true, "-h": true, "-I": true,
	"-L": true, "-l": true, "-m": true, "-Map": true, "-o": true, "-P": true, "-plugin": true, "-plugin-opt": true, "-R": true,
	"-rpath": true, "-rpath-link": true, "-soname": true, "-T": true, "-Tbss": true, "-Tdata": true, "-Ttext": true,
	"-Ttext-segment": true, "-u": true, "-Y": true, "-y": true, "-z": true, "-assert": true, "-auxiliary": true,
	"-defsym": true, "-dynamic-linker": true, "-dynamic-list": true, "-entry": true, "-exclude-libs": true, "-filter": true,
	"-fini": true, "-format": true, "-init": true, "-just-symbols": true, "-library": true, "-library-path": true,
	"-oformat": true, "-output": true, "-retain-symbols-file": true, "-script": true, "-section-start": true,
	"-trace-symbol": true, "-undefined": true, "-version-script": true, "-wrap": true,
}

func parseInvocation(args []string, cwd string) *invocation {
	l := &invocation{args: args, output: -1, files: map[int]string{}}
	var directories []string
	static := false
	library := func(i int, name string) {
		if path := findLibrary(name, directories, static, cwd); path != "" {
			l.files[i] = path
		} else {
			l.missing = append(l.missing, name)
		}
	}
	// Libraries may precede the directories to search.
	for i, a := range args {
		if directory, ok := strings.CutPrefix(a, "-L"); ok {
			if directory == "" && i+1 < len(args) {
				directory = args[i+1]
			}
			directories = append(directories, directory)
		}
	}
	for i := 0; i < len(args); i++ {
		// Long options may have one or two dashes.
		original := args[i]
		a := original
		if strings.HasPrefix(a, "--") && a != "--" {
			a = a[1:]
		}
		a, value, joined := strings.Cut(a, "=")
		if !joined && linkerOptions[a] && i+1 < len(args) {
			i++
			value = args[i]
		}
		switch a {
		case "-o", "-output":
			l.output = i
		case "-shared", "-Bshareable":
			l.shared = true
		case "-r", "-relocatable":
			l.partial = true
		case "-static", "-Bstatic", "-dn", "-non_shared":
			static = true
		case "-Bdynamic", "-dy", "-call_shared":
			static = false
		case "-soname", "-h":
			l.soname = value
		case "-Map":
			l.maps = append(l.maps, value)
		case "-l", "-library":
			library(i, value)
		default:
			if name, ok := strings.CutPrefix(original, "-l"); ok {
				library(i, name)
			} else if !strings.HasPrefix(original, "-") {
				l.files[i] = absolute(cwd, original)
			}
		}
	}
	return l
}

func findLibrary(name string, directories []string, static bool, cwd string) string {
	names := []string{"lib" + name + ".so", "lib" + name + ".a"}
	if static {
		names = names[1:]
	}
	if exact, ok := strings.CutPrefix(name, ":"); ok {
		names = []string{exact}
	}
	for _, d := range directories {
		for _, n := range names {
			path := absolute(cwd, filepath.Join(d, n))
			if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
				return path
			}
		}
	}
	return ""
}

// temporaryObject matches what the compiler driver creates if a command both
// compiles and links.
var temporaryObject = regexp.MustCompile(`^cc[A-Za-z0-9]{6}\.o$`)

func (s *standIn) link(args []string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	l := parseInvocation(args, cwd)
	missing := slices.DeleteFunc(l.missing, func(name string) bool { return !s.isMissing(name) })
	if l.output < 0 || l.partial || len(missing) > 0 || !s.isSource(absolute(cwd, args[l.output])) {
		return s.runActual(args)
	}
	driver, err := s.driverPath()
	if err != nil {
		return err
	}
	r := &recipe{Driver: driver, Args: slices.Clone(args), Output: l.output, Directory: cwd, Environment: environment(os.Environ()), Inputs: map[int]*input{}}
	compiled := false
	for i, path := range l.files {
		if !s.isSource(path) && !temporaryObject.MatchString(filepath.Base(path)) {
			r.Inputs[i] = &input{Path: path}
			continue
		}
		if r.Inputs[i], err = s.describe(path); err != nil {
			// The actual one has a message for this.
			return s.runActual(args)
		}
		compiled = compiled || len(r.Inputs[i].Recipes) > 0 || r.Inputs[i].Archive
	}
	if !compiled {
		// Part of a test, or written in another language.
		return s.runActual(args)
	}
	r.Args[l.output] = ""
	if r.Linker, err = s.actual("collect2"); err != nil {
		return err
	}
	content, err := s.store(r)
	if err != nil {
		return err
	}
	for _, path := range l.maps {
		if err := os.WriteFile(absolute(cwd, path), nil, 0o644); err != nil {
			return err
		}
	}
	template, err := s.template(l.shared, l.soname)
	if err != nil {
		return err
	}
	output := absolute(cwd, args[l.output])
	// A link to another file, or that is in use.
	if err := os.Remove(output); err != nil && !os.IsNotExist(err) {
		return err
	}
	return os.WriteFile(output, bytes.Replace(template, []byte(emptyMarker), []byte(content), 1), 0o777)
}

// isMissing is whether the linker doesn't find a library either. It looks in more
// directories than those that options specify.
func (s *standIn) isMissing(name string) bool {
	linker, err := s.actual("ld")
	if err != nil {
		return true
	}
	output, err := s.cached("library "+name+" for "+linker, func() ([]byte, error) {
		// This fails, but not because of the library if that exists.
		data, _ := runTool(s.directory, environment(os.Environ()), linker, "-o", "/dev/null", "-l"+name)
		return fmt.Append(nil, strings.Contains(string(data), "-l"+name)), nil
	})
	return err != nil || string(output) == "true"
}

// describe returns what a file consists of.
func (s *standIn) describe(path string) (*input, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return s.describeContents(path, data)
}

func (s *standIn) describeContents(path string, data []byte) (*input, error) {
	result := &input{Path: path}
	if isArchive(data) {
		result.Archive = true
		members, err := archiveMembers(path, data)
		if err != nil {
			return nil, err
		}
		for _, m := range members {
			described, err := s.describeContents(m.name, m.data)
			if err != nil {
				return nil, err
			}
			result.Members = append(result.Members, described)
		}
		return result, nil
	}
	if bytes.HasPrefix(data, []byte("\x7fELF")) {
		for _, match := range markers.FindAllSubmatch(data, -1) {
			if name := string(match[1]); !slices.Contains(result.Recipes, name) {
				result.Recipes = append(result.Recipes, name)
			}
		}
	}
	if len(result.Recipes) > 0 {
		return result, nil
	}
	result.Contents = digest(data)
	stored := s.state("contents", result.Contents)
	if _, err := os.Stat(stored); err == nil {
		return result, nil
	}
	return result, writeAtomically(stored, data, 0o644)
}
