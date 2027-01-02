package dryrun

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/binaries"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/patterns"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

var (
	opened   = regexp.MustCompile(`\Aopenat\(AT_FDCWD, "([^"]+)"`)
	executed = regexp.MustCompile(`\A(?:cwd:"([^"]*)" +)?execve\("[^"]*", \[(.*)\]`)
	argument = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"`)

	// Programs that tell what is in compiled code, unless they just remove parts of it.
	inspects = patterns.Full(`(?:.*-)?(objcopy|objdump|readelf|nm|size|strings)`)
	harmless = patterns.Full(`-S|-g|-d|--strip-\w+|--only-keep-debug|--add-gnu-debuglink=.*|--remove-section=.*`)
	compiled = patterns.Full(`.*\.(?:o|os|lo|a|ko|so(?:\.[\d.]+)?)`)
	header   = patterns.Full(`.*\.(?:h|hh|hpp|hxx|inc)`)

	// copies are programs that do the same for any contents.
	copies = map[string]bool{"cp": true, "gzip": true, "install": true}
)

// lines returns those of a file, if there is one.
func lines(name string) ([]string, error) {
	data, err := os.ReadFile(name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	found := map[string]bool{}
	for line := range strings.SplitSeq(string(data), "\n") {
		found[line] = true
	}
	delete(found, "")
	return artifact.SortedKeys(found), nil
}

// eachTrace calls a function for all traces, including that of a command that failed.
func (d *dryRun) eachTrace(visit func(trace []byte) error) error {
	for _, directory := range []string{d.Directory + "/" + earlierDirectory, d.recording(), d.Temporary()} {
		traces, err := filepath.Glob(directory + "/*.trace")
		if err != nil {
			return err
		}
		index := func(name string) int {
			i, _ := strconv.Atoi(strings.TrimSuffix(path.Base(name), ".trace"))
			return i
		}
		slices.SortFunc(traces, func(a, b string) int { return index(a) - index(b) })
		for _, name := range traces {
			data, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			if err := visit(data); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *dryRun) eachLine(visit func(line []byte) error) error {
	return d.eachTrace(func(trace []byte) error {
		for line := range bytes.Lines(trace) {
			if err := visit(bytes.TrimSuffix(line, []byte("\n"))); err != nil {
				return err
			}
		}
		return nil
	})
}

// reportNeededSources writes the names of sources that something else than the stand-in uses.
func (d *dryRun) reportNeededSources() (bool, error) {
	needed := map[string]bool{}
	maps.Copy(needed, d.copied)
	names, err := lines(d.Directory + "/state/needed_sources")
	if err != nil {
		return false, err
	}
	for _, name := range names {
		needed[name] = true
	}
	// This is what convert-element-trace writes.
	if file := d.Directory + "/needed_sources.json"; artifact.Exists(file) {
		names, err := readNames(file)
		if err != nil {
			return false, err
		}
		maps.Copy(needed, names)
	}
	if needed["*"] {
		maps.Copy(needed, d.narrowed)
	}
	read, err := d.read(d.narrowed, needed)
	if err != nil {
		return false, err
	}
	installed, err := d.onlyInstalled(read)
	if err != nil {
		return false, err
	}
	for name := range read {
		if !installed[name] {
			needed[name] = true
		}
	}
	if err := d.addChanged(needed, d.narrowed); err != nil {
		return false, err
	}
	maps.DeleteFunc(needed, func(name string, _ bool) bool { return !d.narrowed[name] })
	used, err := d.read(d.kept, nil)
	if err != nil {
		return false, err
	}
	if err := d.addUsed(used); err != nil {
		return false, err
	}
	maps.Copy(used, needed)
	if err := pyjson.WriteFile(d.Output+"/used_sources.json", artifact.SortedKeys(used)); err != nil || len(needed) == 0 {
		return false, err
	}
	return true, pyjson.WriteFile(d.Output+"/needed_sources.json", artifact.SortedKeys(needed))
}

// addUsed adds those of the kept sources that reading the trace doesn't tell about, for the
// reasons that others are needed for.
func (d *dryRun) addUsed(used map[string]bool) error {
	names, err := lines(d.Directory + "/state/used_sources")
	if err != nil {
		return err
	}
	for name := range d.kept {
		if d.copied[name] {
			used[name] = true
		}
	}
	for _, name := range names {
		used[name] = true
	}
	return d.addChanged(used, d.kept)
}

// read returns those of the given sources that commands read, apart from some. The stand-in
// doesn't count.
func (d *dryRun) read(sources, except map[string]bool) (map[string]bool, error) {
	seen, result := map[string]bool{}, map[string]bool{}
	return result, d.eachLine(func(line []byte) error {
		match := opened.FindSubmatch(line)
		if match == nil || seen[string(match[1])] {
			return nil
		}
		name := string(match[1])
		seen[name] = true
		if !path.IsAbs(name) {
			name = d.Element.BuildRoot + "/" + name
		}
		name, ok := strings.CutPrefix("/"+artifact.Follow(d.Stage.Root, name), d.Element.BuildRoot+"/")
		if ok && sources[name] && !except[name] {
			result[name] = true
		}
		return nil
	})
}

// addChanged adds those that commands change, as they are likely to retain the rest of
// the code.
func (d *dryRun) addChanged(needed, sources map[string]bool) error {
	for name := range sources {
		if needed[name] || !artifact.IsFile(d.root+"/"+name) {
			continue
		}
		same, err := files.Equal(d.root+"/"+name, d.original(name))
		if err != nil {
			return err
		}
		if !same {
			needed[name] = true
		}
	}
	return nil
}

// process is part of what build-tracer tells about each one.
type process struct {
	ID      int          `json:"id"`
	Parent  int          `json:"parent"`
	Process int          `json:"pid"`
	Program string       `json:"program"`
	Files   []fileAccess `json:"files"`
}

func (p *process) onlyCopies() bool {
	if !copies[path.Base(p.Program)] {
		return false
	}
	for _, access := range p.Files {
		if access.Kind == "write" || access.Kind == "update" {
			return false
		}
	}
	return true
}

// onlyInstalled returns those files that commands just copy to where these get installed.
func (d *dryRun) onlyInstalled(names map[string]bool) (map[string]bool, error) {
	if len(names) == 0 {
		return nil, nil
	}
	result := maps.Clone(names)
	lists, err := filepath.Glob(d.Temporary() + "/*.processes")
	if err != nil {
		return nil, err
	}
	earlier, err := filepath.Glob(d.Directory + "/" + earlierDirectory + "/*.processes")
	if err != nil {
		return nil, err
	}
	lists = append(earlier, lists...)
	for _, list := range lists {
		processes, err := bstbuild.ReadLines[process](list)
		if err != nil {
			return nil, err
		}
		for _, p := range processes {
			if p.onlyCopies() {
				continue
			}
			for _, access := range p.Files {
				// The stand-in inspects files, instead of reading these.
				if access.Kind == "read" {
					delete(result, access.Path)
				}
			}
		}
	}
	headers, err := d.installedHeaders()
	if err != nil {
		return nil, err
	}
	// Elements that use this one need these.
	maps.DeleteFunc(result, func(name string, _ bool) bool { return headers[path.Base(name)] })
	return result, nil
}

func (d *dryRun) installedHeaders() (map[string]bool, error) {
	root, err := d.InstallRoot()
	if err != nil {
		return nil, err
	}
	headers := map[string]bool{}
	return headers, errors.Join(
		files.Visit(root+"/usr/include", func(_ string, entry fs.DirEntry) error {
			headers[entry.Name()] = true
			return nil
		}),
		files.Visit(root+"/usr/lib", func(_ string, entry fs.DirEntry) error {
			if header.MatchString(entry.Name()) {
				headers[entry.Name()] = true
			}
			return nil
		}))
}

// checkCommands refuses if these use compiled code.
func (d *dryRun) checkCommands() error {
	inconsequential, err := d.findInconsequential()
	if err != nil {
		return err
	}
	return d.eachLine(func(line []byte) error { return d.checkCommand(line, inconsequential) })
}

// commandOf returns the directory and the arguments of a command that a line is about, if any.
func commandOf(line []byte) (string, []string) {
	match := executed.FindSubmatch(line)
	if match == nil {
		return "", nil
	}
	var arguments []string
	for _, a := range argument.FindAllSubmatch(match[2], -1) {
		arguments = append(arguments, string(a[1]))
	}
	return "/" + string(match[1]), arguments
}

// textrelCheck matches a shell command that has readelf tell whether the linker had to have a
// library change its code when that gets loaded.
var textrelCheck = regexp.MustCompile(`\breadelf -d ([^\s|;]+) *\| *grep (?:-\w+ )*TEXTREL\b`)

// inconsequential has the paths of libraries that something inspects, but that doesn't affect
// the result of the build.
type inconsequential struct {
	// extracted are those that Meson writes the symbols of to a file. It only has these to
	// find out whether to link others again.
	extracted map[string]bool
	// checked are those of which it at most warns that these have text relocations.
	checked map[string]bool
}

func (d *dryRun) findInconsequential() (*inconsequential, error) {
	result := &inconsequential{extracted: map[string]bool{}, checked: map[string]bool{}}
	return result, d.eachLine(func(line []byte) error {
		result.add(line)
		return nil
	})
}

func (n *inconsequential) add(line []byte) {
	directory, arguments := commandOf(line)
	if len(arguments) > 2 && arguments[1] == "-c" {
		for _, match := range textrelCheck.FindAllStringSubmatch(arguments[2], -1) {
			n.checked[absolute(directory, match[1])] = true
		}
	}
	// It is followed by the build directory and the library.
	i := slices.Index(arguments, "symbolextractor")
	if i > 0 && arguments[i-1] == "--internal" && i+2 < len(arguments) {
		n.extracted[absolute(directory, arguments[i+2])] = true
	}
}

func absolute(directory, name string) string {
	if path.IsAbs(name) {
		return path.Clean(name)
	}
	return path.Join(directory, name)
}

func (d *dryRun) checkCommand(line []byte, allowed *inconsequential) error {
	directory, arguments := commandOf(line)
	if len(arguments) == 0 {
		return nil
	}
	var options []string
	program := path.Base(arguments[0])
	tool := inspects.FindStringSubmatch(program)
	arguments = arguments[1:]
	// Libtool uses nm to tell the linker which symbols to export.
	if tool == nil || tool[1] == "nm" && slices.Contains(arguments, "-B") {
		return nil
	}
	// The stand-in got the actual objects for these.
	if d.Options.Programs != nil && isInspector(program) {
		return nil
	}
	for _, a := range arguments {
		if strings.HasPrefix(a, "-") {
			options = append(options, a)
		}
	}
	isHarmful := func(option string) bool { return !harmless.MatchString(option) }
	if tool[1] == "objcopy" && len(options) > 0 && !slices.ContainsFunc(options, isHarmful) {
		return nil
	}
	if changer.MatchString(program) {
		changed, err := lines(d.Directory + "/state/changed")
		if err != nil {
			return err
		}
		if slices.ContainsFunc(arguments, func(a string) bool { return slices.Contains(changed, absolute(directory, a)) }) {
			return nil
		}
	}
	checksDynamic := tool[1] == "readelf" && slices.Equal(options, []string{"-d"})
	for _, a := range arguments {
		full := absolute(directory, a)
		name, ok := strings.CutPrefix(full, d.Element.BuildRoot+"/")
		if !ok || allowed.extracted[full] || checksDynamic && allowed.checked[full] || strings.HasPrefix(path.Base(name), "conftest") {
			continue
		}
		isCompiled := compiled.MatchString(path.Base(name))
		if !isCompiled {
			var err error
			if isCompiled, err = d.isCompiled(full); err != nil {
				return err
			}
		}
		if isCompiled {
			hint := ""
			if d.Options.Programs == nil && isInspector(program) {
				hint = ", which runs_programs in needed.json is for"
			}
			return refusal(fmt.Sprintf("%s uses %s%s", tool[1], name, hint))
		}
	}
	return nil
}

func (d *dryRun) isCompiled(name string) (bool, error) {
	full := d.Stage.Root + "/" + artifact.Follow(d.Stage.Root, name)
	if !artifact.IsFile(full) {
		return false, nil
	}
	return binaries.IsCompiled(full)
}
