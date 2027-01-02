package bstbuild

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/sandbox"
)

// Interfaces have placeholders: empty files, except that programs and headers
// tell that they are one. The files that build-tracer lists as read tell
// whether a command used any. If so, there is no result, but only the names of
// the elements to have the artifacts of. That takes effect after the command
// that did so, as it may be about to use others as well.
//
// Otherwise the result is what it would have been with artifacts: commands have
// not opened any placeholder, so can only have noticed that these files exist,
// or are empty. The exception is ldconfig, which leaves empty libraries out of
// its cache. That only matters to what lists this cache, as they are in the
// default directories.
//
// The same goes for what integration commands of other elements write. Most of
// these create an index of what is in the sandbox, that hardly any build reads.
// With an Integration, placeholders take the place of these files as well. If
// something reads one, what is needed has "integration:" and the name of the
// program that creates it, for that to run the next time, and the elements that
// this needs.
//
// An element can also be there as an artifact, while its interface is known.
// Then this finds out whether that would have sufficed, without having to start
// again each time that something uses a placeholder.

// Integration tells how to write placeholders instead of running integration
// commands.
type Integration struct {
	// Replay is the path of integration-replay.
	Replay string
	// Plan is the output of plan-integration, which has these files.
	Plan string
	// StandIn is the path of integration-stand-in, to use instead of the former two. It
	// finds out which files these are.
	StandIn string
	// WithoutLibraryCache has it take the place of ldconfig as well. Programs then read
	// libraries that ldconfig would open.
	WithoutLibraryCache bool
	// Actual has the names of programs that have to run nevertheless.
	Actual []string
}

// tracked is where the sandbox has files that tell what gets used.
const tracked = "/tmp/interfaces"

const (
	integrationPrefix = "integration:"

	// In place of programs that need to be built.
	placeholderProgram = "#!/bin/sh\necho %[1]s >> " + tracked + "/used_programs\necho \"%[1]s is a placeholder\" >&2\nexit 127\n"
)

var (
	toolDirectories = []string{"/usr/bin", "/usr/sbin"}

	// The dynamic loader logs which libraries it looks for.
	logLibraries = map[string]string{"LD_DEBUG": "files", "LD_DEBUG_OUTPUT": tracked + "/loaded"}

	// It keeps that file open for as long as the process exists. If a script
	// redirects the same descriptor to its output, that gets the messages. So
	// don't have it be one of those that scripts can refer to.
	occupyDescriptors = []string{"/bin/sh", "-c", "exec 3</dev/null 4</dev/null 5</dev/null 6</dev/null 7</dev/null 8</dev/null 9</dev/null; exec \"$@\"", "sh"}

	library      = regexp.MustCompile(`\A(?:.*/)?lib([^/]+?)\.(?:a|so(?:\.[^/]*)?)\z`)
	compiledFile = regexp.MustCompile(`\A.*\.(h|hh|hpp|hxx|c|cc|cpp|cxx|c\+\+|C|m|mm|s|S|asm)\z`)
	// It writes that it needs a library, whether it could load that, and then its path.
	loadedFile  = regexp.MustCompile(`(?m)file=(\S+) \[\d+\]; +(generating link map)?|calling init: (/\S+)$`)
	unquoted    = regexp.MustCompile(`\A[\w@%+=:,./-]+\z`)
	interpreter = regexp.MustCompile(`\A#! *(/\S+)`)

	// Paths don't get escaped, other than quotes and characters that aren't
	// printable.
	executed = regexp.MustCompile(`(?m)^(?:cwd:"([^"]*)" +)?execve\("([^"]*)"`)
)

// Identity is what hard links to the same file have in common.
type Identity struct {
	Device, Inode uint64
}

// fileNames has the names of elements by the identity of their placeholders, or
// of programs in case of those that integration commands would write.
type fileNames map[Identity]string

// Identify returns false for directories, and if there is no such file.
func Identify(full string) (Identity, bool) {
	info, err := os.Lstat(full)
	if err != nil || info.IsDir() {
		return Identity{}, false
	}
	status, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return Identity{}, false
	}
	return Identity{uint64(status.Dev), status.Ino}, true
}

func (f fileNames) add(full, name string) error {
	id, ok := Identify(full)
	if !ok {
		return fmt.Errorf("%s is not a file", full)
	}
	f[id] = name
	return nil
}

// get returns an empty string for any other file.
func (f fileNames) get(full string) string {
	if id, ok := Identify(full); ok {
		return f[id]
	}
	return ""
}

type names map[string]bool

func (n names) add(other names) names {
	maps.Copy(n, other)
	return n
}

// neededError is for commands that need more than an interface.
type neededError struct {
	elements names
}

func (e *neededError) Error() string {
	return "needs to be built: " + strings.Join(artifact.SortedKeys(e.elements), " ")
}

// tracker finds out which placeholders a build uses.
type tracker struct {
	directory string
	files     fileNames
	// needed has the elements whose placeholders got used, but that no command
	// has been stopped for yet.
	needed names
	// found has the ones that are there as an artifact.
	found names
}

func (t *tracker) prepare(b *Build) error {
	t.directory = b.temporary + strings.TrimPrefix(tracked, "/tmp")
	t.files, t.needed, t.found = fileNames{}, names{}, names{}
	return os.Mkdir(t.directory, 0o755)
}

// UseIntegration has integration commands write placeholders.
func (b *Build) UseIntegration(integration *Integration) {
	// Otherwise there is no telling what reads these.
	if sandbox.Available() {
		b.integration = integration
	}
}

// Found returns the elements that are there as an artifact, while their
// interface wouldn't have sufficed.
func (b *Build) Found() []string {
	return artifact.SortedKeys(b.interfaces.found)
}

func copyProgram(from, to string) error {
	data, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	return os.WriteFile(to, data, 0o755)
}

// Quote returns a word for use in a command of a shell.
func Quote(s string) string {
	if unquoted.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

// eachPlaceholder calls a function for the placeholders of all interfaces, with
// the path in the sandbox.
func (b *Build) eachPlaceholder(visit func(name string, a *artifact.Artifact, location, path, kind string) error) error {
	return b.everywhere(func(location, name string) error {
		a := b.Artifacts[name]
		if a.Interface == nil {
			return nil
		}
		for _, file := range artifact.SortedKeys(a.Interface.Placeholders) {
			if err := visit(name, a, location, file, a.Interface.Placeholders[file]); err != nil {
				return err
			}
		}
		return nil
	})
}

// stage has placeholders tell that they get used, for those that can.
func (t *tracker) stage(b *Build) error {
	return b.eachPlaceholder(func(name string, a *artifact.Artifact, location, file, kind string) error {
		full, err := b.Stage.Locate(strings.TrimRight(location, "/") + "/" + file)
		if err != nil {
			return err
		}
		// Another element may have replaced it.
		info, err := os.Stat(full)
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		if a.Built {
			if own, err := os.Stat(a.Path + "/files/" + file); err != nil || !os.SameFile(own, info) {
				return nil
			}
			return t.files.add(full, name)
		}
		if info.Size() > 0 {
			return nil
		}
		switch {
		case kind == "program" || kind == "link" && strings.Contains(file, "/bin/"):
			err = replace(full, fmt.Sprintf(placeholderProgram, Quote(name)), 0o755)
		case compiledFile.MatchString(file):
			err = replace(full, "#error placeholder of "+name+"\n", 0o644)
		default:
			// The file systems of Bonanza's workers identify files by their contents, so
			// this would be the same file as any other empty one.
			err = errors.Join(replace(full, "", info.Mode().Perm()), os.Chtimes(full, info.ModTime(), info.ModTime()))
		}
		return errors.Join(err, t.files.add(full, name))
	})
}

func replace(full, text string, mode fs.FileMode) error {
	if err := os.Remove(full); err != nil {
		return err
	}
	return os.WriteFile(full, []byte(text), mode)
}

func (t *tracker) isPlaceholder(b *Build, name string) bool {
	element := t.files.get(b.Stage.Root + "/" + artifact.Follow(b.Stage.Root, name))
	a := b.Artifacts[element]
	return element != "" && (a == nil || !a.Built)
}

// stageIntegration adds what takes the place of programs that integration commands run.
// It returns the path of that, and the names of these programs.
func (t *tracker) stageIntegration(i *Integration) (string, names, error) {
	tools, program := names{}, i.Replay
	if i.StandIn != "" {
		program = i.StandIn
		output, err := exec.Command(program, "--tools").Output()
		if err != nil {
			return "", nil, err
		}
		for _, tool := range strings.Fields(string(output)) {
			tools[tool] = true
		}
	} else {
		data, err := os.ReadFile(i.Plan)
		if err != nil {
			return "", nil, err
		}
		var plan []struct {
			Tool string `json:"tool"`
		}
		if err := json.Unmarshal(data, &plan); err != nil {
			return "", nil, err
		}
		for _, step := range plan {
			tools[step.Tool] = true
		}
		if err := os.WriteFile(t.directory+"/plan.json", data, 0o644); err != nil {
			return "", nil, err
		}
	}
	return tracked + "/" + path.Base(program), tools, errors.Join(
		os.WriteFile(t.directory+"/marker", []byte(artifact.Marker), 0o644),
		copyProgram(program, t.directory+"/"+path.Base(program)))
}

// replaceTools has either integration-replay or integration-stand-in take the place of the programs that the
// plan has. The function that it returns undoes this, as the build itself may
// use these as well.
func (t *tracker) replaceTools(b *Build) (func() error, error) {
	replaced, standIn := []string{}, ""
	restore := func() error {
		for _, full := range replaced {
			if target, err := os.Readlink(full); err != nil || target != standIn {
				continue
			}
			if err := os.Rename(full+".actual", full); err != nil {
				return err
			}
		}
		return nil
	}
	if b.integration == nil {
		return restore, nil
	}
	standIn, tools, err := t.stageIntegration(b.integration)
	if err != nil {
		return restore, err
	}
	for _, tool := range artifact.SortedKeys(tools) {
		// Without the cache of the dynamic loader, programs may not find
		// libraries that aren't placeholders.
		if tool == "ldconfig" && !b.integration.WithoutLibraryCache || slices.Contains(b.integration.Actual, integrationPrefix+tool) {
			continue
		}
		for _, directory := range toolDirectories {
			full, err := b.Stage.Locate(directory + "/" + tool)
			if err != nil {
				return restore, err
			}
			// One directory can be a symlink to the other.
			if !artifact.Exists(full) || slices.Contains(replaced, full) {
				continue
			}
			if err := os.Rename(full, full+".actual"); err != nil {
				return restore, err
			}
			replaced = append(replaced, full)
			if err := os.Symlink(standIn, full); err != nil {
				return restore, err
			}
		}
	}
	return restore, nil
}

// integrationPlaceholder returns what to report if a file is in place of what
// an integration command would write, or a copy of that.
func integrationPlaceholder(full string) string {
	info, err := os.Lstat(full)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	line, _, _ := bytes.Cut(firstBytes(full, 200), []byte("\n"))
	if !bytes.HasPrefix(line, []byte(artifact.Marker+integrationPrefix)) {
		return ""
	}
	return strings.TrimSpace(string(line[len(artifact.Marker):]))
}

// integrated is for when integration commands have run, successfully or not.
func (t *tracker) integrated(b *Build, err error) error {
	needed := t.check(b, t.used(b).add(t.needed))
	if needed != nil {
		return needed
	}
	if err != nil {
		return err
	}
	return t.addIntegrated(b)
}

// addIntegrated has what integration commands would create count as placeholders.
func (t *tracker) addIntegrated(b *Build) error {
	invocations, err := ReadLines[struct {
		Files []string `json:"files"`
	}](t.directory + "/integration")
	if err != nil {
		return err
	}
	for _, invocation := range invocations {
		for _, name := range invocation.Files {
			full := b.Stage.Root + "/" + artifact.Follow(b.Stage.Root, name)
			// Others may have deleted or replaced it.
			if element := integrationPlaceholder(full); element != "" {
				if err := t.files.add(full, element); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// run runs integration commands, and others that don't get recorded. ldconfig
// opens all libraries, but skips empty ones, so go by those that get loaded
// instead.
func (t *tracker) run(b *Build, command string, environment map[string]string, directory string) error {
	if len(t.files) == 0 && b.integration == nil {
		return b.execute(command, environment, directory, nil)
	}
	if !artifact.Exists(t.directory + "/build-tracer") {
		if err := copyProgram(b.paths.Tracer, t.directory+"/build-tracer"); err != nil {
			return err
		}
	}
	environment = maps.Clone(environment)
	maps.Copy(environment, logLibraries)
	reads := t.directory + "/reads.json"
	if err := removeOld(reads); err != nil {
		return err
	}
	err := b.execute(command, environment, directory, slices.Concat([]string{
		tracked + "/build-tracer", "--out", tracked + "/trace", "--out-reads", tracked + "/reads.json",
		"--source-root", "/nonexistent", "--",
	}, occupyDescriptors))
	if used, readErr := t.readFrom(b, reads, true); readErr != nil {
		err = errors.Join(err, readErr)
	} else {
		t.needed.add(used)
	}
	if err != nil {
		return err
	}
	return t.checkExecuted(b, t.directory+"/trace")
}

// runTraced runs a command that gets recorded, which writes a trace.
func (t *tracker) runTraced(b *Build, command string, environment map[string]string, directory string, wrapper []string, trace string) error {
	reads := b.temporary + "/reads.json"
	if err := removeOld(reads); err != nil {
		return err
	}
	err := b.execute(command, environment, directory, wrapper)
	if len(t.files) == 0 {
		return err
	}
	used, readErr := t.readFrom(b, reads, false)
	if readErr != nil {
		return errors.Join(err, readErr)
	}
	if needed := t.check(b, used); needed != nil {
		return needed
	}
	if err != nil {
		return err
	}
	return t.checkExecuted(b, b.temporary+"/"+trace)
}

func removeOld(name string) error {
	if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// readFrom is like read, for the file that build-tracer writes. That isn't there
// if the command failed to start.
func (t *tracker) readFrom(b *Build, file string, integrates bool) (names, error) {
	paths, err := readList(file)
	if errors.Is(err, fs.ErrNotExist) {
		return names{}, nil
	} else if err != nil {
		return nil, err
	}
	result := t.read(b, paths, integrates)
	if integrates && b.integration != nil && b.integration.WithoutLibraryCache {
		result.add(t.read(b, paths, false))
		delete(result, integrationPrefix+"ldconfig")
	}
	return result, nil
}

// read returns the elements of which a command read placeholders.
func (t *tracker) read(b *Build, paths []string, integrates bool) names {
	result, queue := names{}, []string{}
	for _, name := range paths {
		full := b.Stage.Root + "/" + artifact.Follow(b.Stage.Root, name)
		element := t.files.get(full)
		if element == "" && integrates && b.integration != nil {
			// An earlier command may have created it.
			element = integrationPlaceholder(full)
		}
		isLibrary := library.MatchString(name)
		if element == "" || integrates && isLibrary {
			continue
		}
		result[element] = true
		if isLibrary {
			queue = append(queue, element)
		}
	}
	// What uses a library also reads the ones that this needs, once it is there.
	b.addUses(result, queue)
	return result
}

// addUses adds the elements that others need for their libraries. The ones of
// artifacts are there, so those that they need get read as well, if at all.
func (b *Build) addUses(result names, queue []string) {
	for len(queue) > 0 {
		a := b.Artifacts[queue[len(queue)-1]]
		queue = queue[:len(queue)-1]
		if a == nil || a.Interface == nil || a.Built {
			continue
		}
		for _, name := range a.Interface.Uses {
			if used := b.Artifacts[name]; !result[name] && used != nil && used.Interface != nil {
				result[name] = true
				queue = append(queue, name)
			}
		}
	}
}

// loads returns the libraries that programs got, by path, and the ones that the dynamic
// loader failed to load, given what it logs. It looks for the latter in several directories
// if these are just a name.
func loads(log []byte) (paths, failed names) {
	paths, failed = names{}, names{}
	requested := names{}
	for _, match := range loadedFile.FindAllSubmatch(log, -1) {
		name := string(match[1])
		switch {
		case len(match[3]) > 0:
			paths[string(match[3])] = true
		case len(match[2]) > 0:
			delete(requested, name)
		case requested[name]:
			// Another program of the same process asks for it.
			failed[name] = true
		default:
			requested[name] = true
		}
	}
	return paths, failed.add(requested)
}

// matcher returns a function that tells whether a path in the sandbox can be one of these
// libraries.
func (n names) matcher(root string) func(string) bool {
	// Most paths aren't, so don't look for symlinks in all.
	candidates, resolved := names{}, names{}
	for name := range n {
		if strings.Contains(name, "/") {
			candidates[path.Base(name)] = true
			resolved[artifact.Follow(root, name)] = true
		}
	}
	return func(full string) bool {
		base := path.Base(full)
		return n[base] || candidates[base] && resolved[artifact.Follow(root, full)]
	}
}

// used returns the elements of which programs or libraries that are placeholders
// got used by commands that run runs. Placeholders of libraries fail to load. The
// sandbox can have others by that name, such as those of another C library.
func (t *tracker) used(b *Build) names {
	result := names{}
	add := func(element, format string, arguments ...any) {
		if a := b.Artifacts[element]; !result[element] && (a == nil || !a.Built) {
			b.Log(format, arguments...)
		}
		result[element] = true
	}
	programs, _ := os.ReadFile(t.directory + "/used_programs")
	for line := range strings.Lines(string(programs)) {
		element := strings.TrimSpace(line)
		add(element, "Needs %s, as a command ran one of its programs", element)
	}
	logs, _ := filepath.Glob(t.directory + "/loaded.*")
	if len(logs) == 0 {
		return result
	}
	loaded, failed := names{}, names{}
	for _, log := range logs {
		data, _ := os.ReadFile(log)
		paths, others := loads(data)
		loaded.add(paths)
		failed.add(others)
	}
	// Artifacts count as well, to know which ones are still needed.
	for name := range loaded {
		if element, _ := b.origin(artifact.Follow(b.Stage.Root, name)); element != "" && b.Artifacts[element].Interface != nil {
			result[element] = true
		}
	}
	isFailed := failed.matcher(b.Stage.Root)
	_ = b.everywhere(func(location, name string) error {
		a := b.Artifacts[name]
		if a.Interface == nil {
			return nil
		}
		prefix := strings.TrimRight(location, "/") + "/"
		for file, kind := range a.Interface.Placeholders {
			if (kind == "library" || kind == "link") && isFailed(prefix+file) {
				add(name, "Needs %s, as a program loads %s", name, prefix+file)
			}
		}
		for link := range a.Links {
			if library.MatchString(link) && isFailed(prefix+link) {
				add(name, "Needs %s, as a program loads %s", name, prefix+link)
			}
		}
		return nil
	})
	return result
}

// checkExecuted is for the paths of executed programs. The kernel opens these, so
// build-tracer doesn't list them as read. Placeholders tell, but programs of
// artifacts don't.
func (t *tracker) checkExecuted(b *Build, trace string) error {
	if !b.tracksArtifacts() {
		return nil
	}
	data, err := os.ReadFile(trace)
	if err != nil {
		return err
	}
	var paths []string
	for _, match := range executed.FindAllSubmatch(data, -1) {
		name := string(match[2])
		if !strings.HasPrefix(name, "/") {
			name = string(match[1]) + "/" + name
		}
		paths = append(paths, name)
	}
	slices.Sort(paths)
	paths = slices.Compact(paths)
	for _, name := range paths {
		full := b.Stage.Root + "/" + artifact.Follow(b.Stage.Root, name)
		if script := interpreter.FindSubmatch(firstBytes(full, 256)); script != nil {
			paths = append(paths, string(script[1]))
		}
	}
	return t.check(b, t.read(b, paths, false))
}

func (b *Build) tracksArtifacts() bool {
	for _, a := range b.Artifacts {
		if a.Built && a.Interface != nil {
			return true
		}
	}
	return false
}

// check fails if elements need to be built.
func (t *tracker) check(b *Build, elements names) error {
	missing := names{}
	for name := range elements {
		if a := b.Artifacts[name]; a != nil && a.Built {
			t.found[name] = true
		} else {
			missing[name] = true
		}
	}
	if len(missing) > 0 {
		return &neededError{missing}
	}
	return nil
}

// checkResult is for commands that link to files, or move them.
func (t *tracker) checkResult(b *Build, root string) error {
	elements := t.used(b).add(t.needed)
	if len(t.files) > 0 {
		if err := visitFiles(root, func(full string) error {
			if name := t.files.get(full); name != "" {
				elements[name] = true
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return t.check(b, elements)
}

// split returns the elements to build if an error is about these.
func (t *tracker) split(err error) ([]string, error) {
	var needed *neededError
	if errors.As(err, &needed) {
		return artifact.SortedKeys(needed.elements), nil
	}
	return nil, err
}

// toBuild adds what programs that integration commands have to run need: the
// elements that these are from, and the ones with libraries that they use.
func (t *tracker) toBuild(b *Build, elements []string) []string {
	programs, result := names{}, names{}
	for _, name := range elements {
		result[name] = true
		if tool, ok := strings.CutPrefix(name, integrationPrefix); ok {
			for _, directory := range toolDirectories {
				programs[directory+"/"+tool] = true
			}
		}
	}
	var queue []string
	_ = b.eachPlaceholder(func(name string, _ *artifact.Artifact, location, file, _ string) error {
		if programs[strings.TrimRight(location, "/")+"/"+file] && !result[name] {
			result[name] = true
			queue = append(queue, name)
		}
		return nil
	})
	b.addUses(result, queue)
	return artifact.SortedKeys(result)
}
