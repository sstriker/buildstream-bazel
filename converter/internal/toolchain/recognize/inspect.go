package recognize

import (
	"bytes"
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
	// Unknown are the files that no element provides.
	Unknown []string `json:"unknown,omitempty"`
}

// headers are the ones of the C and C++ standards, and some of POSIX.
var headers = map[string]string{
	"c": "assert ctype errno fenv float inttypes limits locale math setjmp signal stdalign stdarg stdatomic " +
		"stdbool stddef stdint stdio stdlib string threads time wchar wctype dirent dlfcn fcntl netdb " +
		"pthread sys/socket sys/stat sys/types sys/wait unistd",
	"c++": "algorithm atomic chrono filesystem fstream functional iostream map memory mutex regex " +
		"string thread unordered_map vector",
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
	path, language, version, target, private string
	family                                   *family
}

// Inspect asks compilers what they are and what they use, given the paths of
// drivers. An element can use several toolchains, such as one for programs that it
// only runs while it builds. This needs to run where the compilers do.
//
// The result for a toolchain doesn't depend on which of its drivers this gets.
func Inspect(drivers []string) ([]*Toolchain, error) {
	directory, err := os.MkdirTemp("", "recognize-toolchain")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(directory)
	inspections := map[string]*inspection{}
	for _, path := range withCounterparts(drivers) {
		c, err := identifyDriver(path)
		if err != nil {
			return nil, err
		}
		if c == nil {
			continue
		}
		i, ok := inspections[c.private]
		if !ok {
			i = newInspection(c, directory)
			inspections[c.private] = i
		}
		if _, ok := i.toolchain.Drivers[c.language]; ok {
			continue // Another name of the same compiler.
		}
		if err := i.driver(c); err != nil {
			return nil, err
		}
	}
	if len(inspections) == 0 {
		return nil, fmt.Errorf("no compiler of a known family among %s", strings.Join(drivers, ", "))
	}
	var result []*Toolchain
	for _, private := range slices.Sorted(maps.Keys(inspections)) {
		t, err := inspections[private].finish()
		if err != nil {
			return nil, err
		}
		result = append(result, t)
	}
	return result, nil
}

func newInspection(c *candidate, directory string) *inspection {
	return &inspection{
		toolchain: &Toolchain{
			Family: c.family.name, Version: c.version, Target: c.target, Private: c.private,
			Drivers: map[string]string{}, Programs: map[string]string{}, IncludeDirectories: map[string][]string{}, Links: []string{},
		},
		family:    c.family,
		directory: directory,
		files:     map[string]bool{},
	}
}

func (i *inspection) finish() (*Toolchain, error) {
	t := i.toolchain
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
func withCounterparts(drivers []string) []string {
	result := slices.Clone(drivers)
	for _, path := range drivers {
		base := filepath.Base(path)
		match := driver.FindStringSubmatchIndex(base)
		if match == nil {
			continue
		}
		name := base[match[2]:match[3]]
		other, ok := counterparts[name]
		if !ok {
			continue
		}
		counterpart := filepath.Join(filepath.Dir(path), base[:match[2]]+other+base[match[3]:])
		if _, err := os.Stat(counterpart); err == nil && !slices.Contains(result, counterpart) {
			result = append(result, counterpart)
		}
	}
	return result
}

// identifyDriver returns what a driver is, or nil if its family isn't known.
func identifyDriver(path string) (*candidate, error) {
	lang := language(filepath.Base(path))
	if lang == "" {
		return nil, fmt.Errorf("%s doesn't have the name of a compiler", path)
	}
	output, err := run(path, "-v")
	if err != nil {
		return nil, fmt.Errorf("%s -v: %w\n%s", path, err, output)
	}
	f, version := identify(output)
	if f == nil {
		return nil, nil
	}
	private, err := run(path, f.private)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w\n%s", path, f.private, err, private)
	}
	private = strings.TrimSpace(private)
	if info, err := os.Stat(private); err == nil && !info.IsDir() {
		private = filepath.Dir(private)
	}
	return &candidate{path, lang, version, value(output, "Target: "), final(filepath.Clean(private)), f}, nil
}

// run returns what a compiler prints, of which most goes to the standard error.
func run(program string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	command := exec.CommandContext(ctx, program, args...)
	command.Env = append(os.Environ(), "LC_ALL=C")
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	err := command.Run()
	return output.String(), err
}

func (i *inspection) driver(c *candidate) error {
	i.toolchain.Drivers[c.language] = c.path
	// Not the link that has the name that a build uses, as others may use another.
	i.add(final(c.path))
	i.addPrograms(c.path)
	if err := i.addPrivate(); err != nil {
		return err
	}
	return i.addUsed(c.path, c.language)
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

func (i *inspection) addPrograms(driver string) {
	for _, name := range i.family.programs {
		output, err := run(driver, "-print-prog-name="+name)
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
func (i *inspection) addUsed(driver, lang string) error {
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
	// Without a C library, some headers of the compiler refer to absent ones.
	rule, _ := run(driver, "-v", "-E", "-M", "-MF", i.directory+"/main.d", source)
	i.toolchain.IncludeDirectories[lang] = searched(rule)
	if dependencies, err := os.ReadFile(i.directory + "/main.d"); err == nil {
		for _, file := range prerequisites(string(dependencies)) {
			if file != source {
				i.add(file)
			}
		}
	}
	main := i.directory + "/program." + filepath.Ext(source)[1:]
	if err := os.WriteFile(main, []byte("int main(void) { return 0; }\n"), 0o666); err != nil {
		return err
	}
	output, err := run(driver, "-o", i.directory+"/program", main, "-Wl,--trace")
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
	return i.addNeeded(i.directory + "/program")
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

// digest identifies a toolchain by the paths and contents of its files. Drivers
// can have several names, so for these it is just the contents.
func digest(t *Toolchain) (string, error) {
	drivers := map[string]bool{}
	for _, path := range t.Drivers {
		drivers[final(path)] = true
	}
	all := sha256.New()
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
