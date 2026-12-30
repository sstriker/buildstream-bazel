package recognize

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Toolchain is a compiler and all that it uses, other than what a project adds.
type Toolchain struct {
	Family  string `json:"family"`
	Version string `json:"version"`
	Target  string `json:"target"`
	// Options are the ones that select what this compiles for, such as --target of
	// Clang. With others, the same compiler is another toolchain.
	Options []string `json:"options,omitempty"`
	// ExecCPU is the architecture that the compiler runs on, and TargetCPU the one
	// that it compiles for, by the names that Bazel's @platforms//cpu has.
	ExecCPU   string `json:"exec_cpu"`
	TargetCPU string `json:"target_cpu"`
	// Sysroot is the directory with the headers and libraries of the target, if
	// that isn't the root. A cross compiler has one, even for the same architecture.
	Sysroot string `json:"sysroot,omitempty"`
	// Private is the directory with headers and libraries that only this compiler
	// uses. It tells apart several of the same version.
	Private string `json:"private"`
	// Drivers has a path for each language.
	Drivers map[string]string `json:"drivers"`
	// Programs has the paths of others, by name.
	Programs map[string]string `json:"programs"`
	// IncludeDirectories are those that the compiler searches by itself, by language.
	IncludeDirectories map[string][]string `json:"include_directories"`
	// Links has the languages that programs can be linked of. A compiler that has
	// to build the C library first can't do so.
	Links []string `json:"links"`
	// Files are the paths of all the above and what these need. Symbolic links are
	// among these, as well as what they refer to.
	Files []string `json:"files,omitempty"`
	// Digest is that of the paths and contents of these files.
	Digest string `json:"digest"`
	// Providers are the elements that these files are from.
	Providers []string `json:"providers,omitempty"`
	// DriverProviders are the ones that the compiler itself is from.
	DriverProviders []string `json:"driver_providers,omitempty"`
	// ProgramProviders are those that the other programs are from.
	ProgramProviders []string `json:"program_providers,omitempty"`
	// ImplicitProviders have headers and libraries that any program uses, without
	// options that refer to these. Others only have what the compiler needs to run.
	ImplicitProviders []string `json:"implicit_providers,omitempty"`
	// Unknown are the files that no element provides.
	Unknown []string `json:"unknown,omitempty"`

	// implicit are the paths of the files that ImplicitProviders is about.
	implicit []string
}

// headers are the ones of the C and C++ standards, and some of POSIX.
var headers = map[string]string{
	"c": "assert ctype errno fenv float inttypes limits locale math setjmp signal stdalign stdarg stdatomic " +
		"stdbool stddef stdint stdio stdlib string threads time wchar wctype dirent dlfcn fcntl netdb " +
		"pthread sys/socket sys/stat sys/types sys/wait unistd",
	"c++": "algorithm atomic chrono filesystem fstream functional iostream map memory mutex regex " +
		"string thread unordered_map vector",
}

// programs use the library of the language, as a compiler can have none for C++.
var programs = map[string]string{
	"c":   "int main(void) { return 0; }\n",
	"c++": "#include <iostream>\nint main() { std::cout << 1; }\n",
}

const timeout = time.Minute

type inspection struct {
	toolchain *Toolchain
	family    *family
	directory string
	files     map[string]bool
}

// candidate is a driver that turned out to be a compiler.
type candidate struct {
	Compiler
	language, version, target, private string
	family                             *family
}

// Inspect asks compilers what they are and what they use, given the
// drivers that a build runs. An element can use several toolchains, such as one for programs that it
// only runs while it builds. This needs to run where the compilers do.
//
// The result for a toolchain doesn't depend on which of its drivers this gets.
func Inspect(drivers []Compiler) ([]*Toolchain, error) {
	directory, err := os.MkdirTemp("", "recognize-toolchain")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(directory)
	inspections := map[string]*inspection{}
	for _, compiler := range withCounterparts(drivers) {
		c, err := identifyDriver(compiler)
		if err != nil {
			return nil, err
		}
		if c == nil {
			continue
		}
		key := strings.Join(append([]string{c.private}, c.Options...), "\x00")
		i, ok := inspections[key]
		if !ok {
			i = newInspection(c, directory)
			inspections[key] = i
		}
		if _, ok := i.toolchain.Drivers[c.language]; ok {
			continue // Another name of the same compiler.
		}
		if err := i.driver(c); err != nil {
			return nil, err
		}
	}
	if len(inspections) == 0 {
		return nil, fmt.Errorf("no compiler of a known family among %v", drivers)
	}
	var result []*Toolchain
	digests := map[string]bool{}
	// This has the ones with the fewest options first.
	for _, key := range slices.Sorted(maps.Keys(inspections)) {
		t, err := inspections[key].finish()
		if err != nil {
			return nil, err
		}
		// Options can ask for what is the default, such as -m64.
		if !digests[t.Digest] {
			digests[t.Digest] = true
			result = append(result, t)
		}
	}
	return result, nil
}

// Runnable leaves out drivers that don't run. When these are all that a system has,
// rather than what a build runs, that may include links to nothing, or scripts for a
// compiler that isn't there.
func Runnable(drivers []Compiler) []Compiler {
	return slices.DeleteFunc(slices.Clone(drivers), func(c Compiler) bool {
		_, err := c.run("-v")
		return err != nil
	})
}

func newInspection(c *candidate, directory string) *inspection {
	return &inspection{
		toolchain: &Toolchain{
			Family: c.family.name, Version: c.version, Target: c.target, Private: c.private,
			Options: c.Options, Sysroot: sysroot(c),
			Drivers: map[string]string{}, Programs: map[string]string{}, IncludeDirectories: map[string][]string{}, Links: []string{},
		},
		family:    c.family,
		directory: directory,
		files:     map[string]bool{},
	}
}

func (i *inspection) finish() (*Toolchain, error) {
	t := i.toolchain
	t.ExecCPU = i.execCPU()
	if err := i.addNeededLibraries(); err != nil {
		return nil, err
	}
	t.Files = slices.Sorted(maps.Keys(i.files))
	slices.Sort(t.Links)
	var err error
	t.Digest, err = digest(t)
	return t, err
}

// withCounterparts adds the drivers for other languages that are next to those that
// a build uses.
func withCounterparts(drivers []Compiler) []Compiler {
	result := slices.Clone(drivers)
	for _, c := range drivers {
		base := filepath.Base(c.Path)
		match := driver.FindStringSubmatchIndex(base)
		if match == nil {
			continue
		}
		name := base[match[2]:match[3]]
		other, ok := counterparts[name]
		if !ok {
			continue
		}
		counterpart := filepath.Join(filepath.Dir(c.Path), base[:match[2]]+other+base[match[3]:])
		// If it is among the others already, the first one counts.
		if _, err := os.Stat(counterpart); err == nil {
			result = append(result, Compiler{counterpart, c.Options})
		}
	}
	// Scripts such as c89 run another driver, which is the actual one.
	slices.SortStableFunc(result, func(a, b Compiler) int {
		return cmp.Compare(isScript(a.Path), isScript(b.Path))
	})
	return result
}

// isScript returns 1 for programs that aren't ELF files, and 0 for others.
func isScript(path string) int {
	if cpu(final(path)) == "" {
		return 1
	}
	return 0
}

// identifyDriver returns what a driver is, or nil if its family isn't known.
func identifyDriver(c Compiler) (*candidate, error) {
	lang := language(filepath.Base(c.Path))
	if lang == "" {
		return nil, fmt.Errorf("%s doesn't have the name of a compiler", c.Path)
	}
	output, err := c.run("-v")
	if err != nil {
		return nil, fmt.Errorf("%s -v: %w\n%s", c.Path, err, output)
	}
	f, version := identify(output)
	if f == nil {
		return nil, nil
	}
	private, err := c.run(f.private)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w\n%s", c.Path, f.private, err, private)
	}
	private = strings.TrimSpace(private)
	if info, err := os.Stat(private); err == nil && !info.IsDir() {
		private = filepath.Dir(private)
	}
	return &candidate{c, lang, version, value(output, "Target: "), final(filepath.Clean(private)), f}, nil
}

// sysroot returns where a compiler has the headers and libraries of its target, or
// nothing if that is the root.
func sysroot(c *candidate) string {
	result := ""
	// Clang only has the option to set it.
	if output, err := c.run("-print-sysroot"); err == nil {
		result = strings.TrimSpace(output)
	}
	for _, option := range c.Options {
		if path, ok := strings.CutPrefix(option, "--sysroot="); ok {
			result = path
		}
	}
	if result == "" || filepath.Clean(result) == "/" {
		return ""
	}
	return final(filepath.Clean(result))
}

// run returns what a compiler prints, of which most goes to the standard error.
func (c Compiler) run(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	command := exec.CommandContext(ctx, c.Path, slices.Concat(c.Options, args)...)
	command.Env = append(os.Environ(), "LC_ALL=C")
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	err := command.Run()
	return output.String(), err
}

func (i *inspection) driver(c *candidate) error {
	i.toolchain.Drivers[c.language] = c.Path
	// Not the link that has the name that a build uses, as others may use another.
	i.add(final(c.Path))
	i.addPrograms(c.Compiler)
	before := maps.Clone(i.files)
	if err := i.addPrivate(); err != nil {
		return err
	}
	if err := i.addUsed(c.Compiler, c.language); err != nil {
		return err
	}
	for _, file := range slices.Sorted(maps.Keys(i.files)) {
		if !before[file] {
			i.toolchain.implicit = append(i.toolchain.implicit, file)
		}
	}
	return nil
}

// value returns the rest of the line that starts with a text.
func value(output, prefix string) string {
	for line := range strings.Lines(output) {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			return strings.TrimSpace(rest)
		}
	}
	return ""
}

func (i *inspection) addPrograms(driver Compiler) {
	for _, name := range i.family.programs {
		output, err := driver.run("-print-prog-name=" + name)
		if err != nil {
			continue
		}
		// This is just the name if the compiler has no other than the one in PATH.
		path, err := exec.LookPath(strings.TrimSpace(output))
		if err != nil {
			continue
		}
		i.toolchain.Programs[name] = clean(path)
		i.add(path)
	}
}

// addPrivate adds the directory that only this compiler uses. It has headers and
// libraries for options that projects may use.
func (i *inspection) addPrivate() error {
	if info, err := os.Stat(i.toolchain.Private); err != nil || !info.IsDir() {
		return nil
	}
	return filepath.WalkDir(i.toolchain.Private, func(file string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			i.add(file)
		}
		return err
	})
}

// addUsed adds the headers and libraries that compiling and linking a small
// program uses.
func (i *inspection) addUsed(driver Compiler, lang string) error {
	source := i.directory + "/main." + map[string]string{"c": "c", "c++": "cc"}[lang]
	var body strings.Builder
	for _, name := range strings.Fields(headers[lang]) {
		if lang == "c" {
			name += ".h"
		}
		fmt.Fprintf(&body, "#if __has_include(<%s>)\n#include <%s>\n#endif\n", name, name)
	}
	if err := os.WriteFile(source, []byte(body.String()), 0o666); err != nil {
		return err
	}
	// Without a C library, some headers of the compiler refer to absent ones. This
	// then doesn't write any.
	if err := os.RemoveAll(i.directory + "/main.d"); err != nil {
		return err
	}
	rule, _ := driver.run("-v", "-E", "-M", "-MF", i.directory+"/main.d", source)
	i.toolchain.IncludeDirectories[lang] = searched(rule)
	if dependencies, err := os.ReadFile(i.directory + "/main.d"); err == nil {
		for _, file := range prerequisites(string(dependencies)) {
			if file != source {
				i.add(file)
			}
		}
	}
	main := i.directory + "/program." + filepath.Ext(source)[1:]
	if err := os.WriteFile(main, []byte(programs[lang]), 0o666); err != nil {
		return err
	}
	if _, err := driver.run("-c", "-o", i.directory+"/object.o", main); err == nil {
		i.toolchain.TargetCPU = cpu(i.directory + "/object.o")
	}
	output, err := driver.run("-o", i.directory+"/program", main, "-Wl,--trace")
	if err != nil {
		return nil
	}
	i.toolchain.Links = append(i.toolchain.Links, lang)
	for line := range strings.Lines(output) {
		// Members of archives have the name of the archive first.
		file, _, _ := strings.Cut(strings.TrimSpace(line), "(")
		if strings.HasPrefix(file, "/") && !strings.HasPrefix(file, os.TempDir()+"/") {
			i.add(file)
		}
	}
	return i.addNeeded(i.directory+"/program", i.toolchain.Sysroot)
}

// searched returns the directories that -v lists.
func searched(output string) []string {
	_, rest, _ := strings.Cut(output, "#include <...> search starts here:\n")
	list, _, _ := strings.Cut(rest, "End of search list.")
	var result []string
	for line := range strings.Lines(list) {
		result = append(result, clean(strings.TrimSpace(line)))
	}
	return result
}

var separator = regexp.MustCompile(`(?:\\\n|\s)+`)

// prerequisites returns those of a makefile with one rule.
func prerequisites(makefile string) []string {
	_, rest, _ := strings.Cut(makefile, ":")
	return strings.Fields(separator.ReplaceAllString(rest, " "))
}

// clean resolves symbolic links in the directory of a path, but not the last one.
func clean(path string) string {
	directory, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return filepath.Clean(path)
	}
	return filepath.Join(directory, filepath.Base(path))
}

// final follows symbolic links.
func final(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

// add adds a file, and if it is a symbolic link, what that refers to. Whatever
// provides the link matters as well.
func (i *inspection) add(path string) {
	for {
		path = clean(path)
		info, err := os.Lstat(path)
		if err != nil || info.IsDir() || i.files[path] {
			return
		}
		i.files[path] = true
		target, err := os.Readlink(path)
		if err != nil {
			return
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		path = target
	}
}

// digest identifies a toolchain by the paths and contents of its files, and what it
// compiles for. Drivers can have several names, so for these it is just the
// contents.
func digest(t *Toolchain) (string, error) {
	drivers := map[string]bool{}
	for _, path := range t.Drivers {
		drivers[final(path)] = true
	}
	all := sha256.New()
	fmt.Fprintf(all, "%s\x00%s\x00", t.ExecCPU, t.TargetCPU)
	for _, path := range t.Files {
		name := path
		if drivers[path] {
			name = "driver"
		}
		if target, err := os.Readlink(path); err == nil {
			fmt.Fprintf(all, "%s\x00link\x00%s\x00", name, target)
			continue
		}
		one := sha256.New()
		file, err := os.Open(path)
		if err != nil {
			return "", err
		}
		_, err = io.Copy(one, file)
		file.Close()
		if err != nil {
			return "", err
		}
		fmt.Fprintf(all, "%s\x00file\x00%x\x00", name, one.Sum(nil))
	}
	return hex.EncodeToString(all.Sum(nil)), nil
}
