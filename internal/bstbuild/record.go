package bstbuild

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/parallel"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// A recording has how the commands of an element build it, to derive BUILD files
// from. It is a directory that contains:
//
//	<n>.trace       what the command with that index ran, written by build-tracer
//	files/          files that the build created or changed, such as headers,
//	                including sources that it deleted after compiling them
//	changes.json    paths of other changes, relative to the root of the sources:
//	                compiled code, for which knowing that it exists suffices,
//	                symlinks and their targets, and what got deleted
//	reads.json      headers and libraries of dependencies that got used, and
//	                which element each of them is from
//
// The sources themselves are not part of it.

// maximumSize is that of files that aren't code. Large files that a build
// generates are typically data, which conversions don't need. Code can be large
// as well: LLVM generates a header that exceeds this.
const maximumSize = 16 << 20

var (
	code = regexp.MustCompile(`\A.*\.([chS]|cc|cpp|cxx|hh|hpp|hxx|inc|inl|ipp|tcc|def|tbl|s)\z`)

	// These differ every time: logs with times or names of temporary files, and
	// what checks of CMake and Autoconf leave behind in directories with random
	// names.
	volatile  = regexp.MustCompile(`\A(.*/)?(config\.log|\.ninja_deps|\.ninja_log|CMakeConfigureLog\.yaml|CMakeScratch/.*)\z`)
	transient = regexp.MustCompile(`\A(.*/)?conf[A-Za-z0-9]{6}/(conf[a-z]*\.h|defines\.awk|out|stdin|subs1?\.awk)\z`)

	// Libraries whose name has a version get read by programs that use them, as
	// opposed to the linker. Plugins don't have the prefix of libraries.
	relevant = regexp.MustCompile(`\A(.*/include/.*|.*\.(a|h|o)|.*/lib[^/]*\.so)\z`)
)

// content identifies what a file has, or a symlink refers to.
type content struct {
	link   bool
	target string
	digest [sha256.Size]byte
}

// snapshot returns the contents of all files. Bonanza's workers don't store
// modification times.
func snapshot(root string) (map[string]content, error) {
	result := map[string]content{}
	var lock sync.Mutex
	p := parallel.New()
	err := p.Wait(artifact.Walk(root, func(name string, entry fs.DirEntry) error {
		switch {
		case entry.IsDir():
			if entry.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		case entry.Type()&fs.ModeSymlink == 0 && !entry.Type().IsRegular():
			return nil
		}
		return p.Run(func() error {
			value, err := contentOf(root+"/"+name, entry.Type())
			lock.Lock()
			defer lock.Unlock()
			result[name] = value
			return err
		})
	}))
	return result, err
}

func contentOf(name string, mode fs.FileMode) (content, error) {
	if mode&fs.ModeSymlink != 0 {
		target, err := os.Readlink(name)
		return content{link: true, target: target}, err
	}
	file, err := os.Open(name)
	if err != nil {
		return content{}, err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return content{}, err
	}
	return content{digest: [sha256.Size]byte(hash.Sum(nil))}, nil
}

func firstBytes(name string, count int64) []byte {
	file, err := os.Open(name)
	if err != nil {
		return nil
	}
	defer file.Close()
	data, _ := io.ReadAll(io.LimitReader(file, count))
	return data
}

// isExcluded returns whether knowing that a file exists suffices.
func isExcluded(name string) bool {
	magic := string(firstBytes(name, 8))
	for _, prefix := range []string{"\x7fELF", "!<arch>\n", "!<thin>\n"} {
		if strings.HasPrefix(magic, prefix) {
			return true
		}
	}
	info, err := os.Stat(name)
	return err == nil && info.Size() > maximumSize && !code.MatchString(name)
}

func copyTo(from, to string) error {
	if err := os.MkdirAll(path.Dir(to), 0o755); err != nil {
		return err
	}
	data, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	return os.WriteFile(to, data, 0o644)
}

// origin returns which dependency provides a file, given its path without
// symlinks, and the path in there. The name is empty for what integration
// commands or this element wrote.
func (b *Build) origin(resolved string) (string, string) {
	full, err := os.Stat(b.Stage.Root + "/" + resolved)
	if err != nil {
		return "", resolved
	}
	for _, location := range slices.Backward(b.Element.Layout) {
		prefix := ""
		if location.Directory != "/" {
			prefix = strings.Trim(location.Directory, "/") + "/"
		}
		relative, ok := strings.CutPrefix(resolved, prefix)
		if !ok {
			continue
		}
		for _, name := range slices.Backward(location.Elements) {
			candidate, err := os.Stat(b.Artifacts[name].Path + "/files/" + relative)
			if err == nil && os.SameFile(candidate, full) {
				return name, relative
			}
		}
	}
	return "", resolved
}

func (b *Build) origins(reads map[string]bool) map[string]map[string]string {
	result := map[string]map[string]string{}
	for read := range reads {
		if !relevant.MatchString(read) {
			continue
		}
		resolved := artifact.Follow(b.Stage.Root, read)
		if !artifact.IsFile(b.Stage.Root + "/" + resolved) {
			continue
		}
		name, relative := b.origin(resolved)
		if result[name] == nil {
			result[name] = map[string]string{}
		}
		result[name][read] = relative
	}
	return result
}

func readList(name string) ([]string, error) {
	data, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	var result []string
	return result, json.Unmarshal(data, &result)
}

// record runs all commands of an element that builds something from sources.
func (b *Build) record() error {
	return b.Record(b.Element.commandsToExecute, b.Element.environment, b.paths.Tracer, b.paths.Recording, b.interfaces.runTraced)
}

// RunTraced runs a command with a wrapper that writes a trace.
type RunTraced func(b *Build, command string, environment map[string]string, directory string, wrapper []string, trace string) error

// Record writes a recording of commands, given the path of build-tracer.
func (b *Build) Record(commands []string, environment map[string]string, tracer, output string, run RunTraced) error {
	e := b.Element
	directory, err := b.Stage.Directory(e.BuildRoot)
	if err != nil {
		return err
	}
	root := b.Stage.Root + "/" + directory
	// In the sandbox, this is /tmp.
	if err := copyProgram(tracer, b.temporary+"/build-tracer"); err != nil {
		return err
	}
	before, err := snapshot(root)
	if err != nil {
		return err
	}
	reads := map[string]bool{}
	for i, command := range commands {
		trace := fmt.Sprintf("%d.trace", i)
		if err := run(b, command, environment, e.Directory, []string{
			"/tmp/build-tracer", "--out", "/tmp/" + trace, "--out-reads", "/tmp/reads.json",
			"--out-generated", "/tmp/generated", "--source-root", e.BuildRoot, "--",
		}, trace); err != nil {
			return err
		}
		if err := errors.Join(copyTo(b.temporary+"/"+trace, output+"/"+trace), os.Remove(b.temporary+"/"+trace)); err != nil {
			return err
		}
		list, err := readList(b.temporary + "/reads.json")
		if err != nil {
			return err
		}
		for _, name := range list {
			reads[name] = true
		}
	}
	b.Stage.Forget()
	if err := pyjson.WriteFile(output+"/reads.json", b.origins(reads)); err != nil {
		return err
	}
	after, err := snapshot(root)
	if err != nil {
		return err
	}
	if err := b.recordDeleted(after, output); err != nil {
		return err
	}
	return recordChanges(root, before, after, output)
}

// recordDeleted copies what build-tracer kept of files that got deleted.
func (b *Build) recordDeleted(after map[string]content, output string) error {
	generated := b.temporary + "/generated"
	if !artifact.IsDirectory(generated) {
		return nil
	}
	kept, err := snapshot(generated)
	if err != nil {
		return err
	}
	for name := range kept {
		if _, exists := after[name]; exists || volatile.MatchString(name) || transient.MatchString(name) {
			continue
		}
		if err := copyTo(generated+"/"+name, output+"/files/"+name); err != nil {
			return err
		}
	}
	return nil
}

func recordChanges(root string, before, after map[string]content, output string) error {
	compiled, deleted, links := []string{}, []string{}, map[string]string{}
	for _, name := range artifact.SortedKeys(after) {
		if previous, ok := before[name]; ok && previous == after[name] || volatile.MatchString(name) {
			continue
		}
		full := root + "/" + name
		switch {
		case after[name].link:
			links[name] = after[name].target
		case isExcluded(full):
			compiled = append(compiled, name)
		default:
			if err := copyTo(full, output+"/files/"+name); err != nil {
				return err
			}
		}
	}
	for _, name := range artifact.SortedKeys(before) {
		if _, ok := after[name]; !ok {
			deleted = append(deleted, name)
		}
	}
	return pyjson.WriteFile(output+"/changes.json", map[string]any{"compiled": compiled, "deleted": deleted, "links": links})
}
