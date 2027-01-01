// Package configure configures an element, for the package dryrun to continue with the
// result.
//
// That is separate, as configuring takes most of the time, while its result hardly ever
// changes. The sources are those that narrow-sources stages for this: most only consist
// of a marker with their own path.
//
// Commands may copy these, in which case Apply replaces the copy. If they do anything
// else with one, the output just has needed_sources.json. The option "kept" is a directory
// with those that turned out to be needed earlier, and the output always has kept.json with
// their names. If the interface of a dependency doesn't suffice, it has needed.json.
//
// Headers in these interfaces also consist of a marker, unless the option "headers" is a
// directory with their contents. See the package headers. If commands use others, or copy
// one, the output has needed_headers.json with the names that follow the markers.
//
// Nothing takes the place of the compiler, as checks need an actual one. So this refuses
// elements of which these commands also build something that remains. The same goes for
// those that change files elsewhere than below the root of the sources. The output then
// has failure.json, and the dry run is of all commands.
//
// Otherwise it has:
//
//	tree/           regular files that got created or changed
//	changes.json    other changes, relative to the root of the sources: copies of
//	                files with a marker and what these are a copy of, symlinks and
//	                their targets, directories, and what got deleted
package configure

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/binaries"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/introspect"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/narrow"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/patterns"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/sandbox"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

var (
	// These differ each time, or aren't of use anymore.
	unused = patterns.Full(`(?:.*/)?(?:a\.out|autom4te\.cache|config\.log|conftest(?:\.\w+)*|confdefs\.h` +
		`|CMakeFiles/(?:CMakeScratch|CheckTypeSize|[\d.]+/CMakeDetermineCompilerABI_\w+\.bin)|meson-(?:logs/[^/]*|private/(?:sanitycheck\w*\.exe|tmp\w+)))(?:/.*)?`)
	marked = regexp.MustCompile(regexp.QuoteMeta(artifact.Marker) + `(.+)\n`)
	// Files can have more on the same line, if a command wrote these.
	integrated = regexp.MustCompile(`\A` + regexp.QuoteMeta(bstbuild.IntegrationPrefix) + `[\w.+-]+`)
)

// Changes are what commands did to the sources, other than to write regular files.
type Changes struct {
	Copies      map[string]string `json:"copies"`
	Deleted     []string          `json:"deleted"`
	Directories []string          `json:"directories"`
	Links       map[string]string `json:"links"`
}

type state struct {
	content    bstbuild.Content
	executable bool
}

type configuration struct {
	*introspect.Conversion
	root   string
	before map[string]state
	// contents has names of files that commands did more with than copying these.
	contents map[string]bool
	started  int64
	// present has the names of files that aren't sources before that, by directory.
	present map[string]string
}

// refusal is for elements that can't be configured separately.
type refusal string

func (r refusal) Error() string {
	return string(r)
}

// Execute configures the element.
func Execute(conversion *introspect.Conversion) error {
	c := &configuration{Conversion: conversion, contents: map[string]bool{}}
	err := c.execute()
	var refused refusal
	if errors.As(err, &refused) {
		message := string(refused)
		return c.WriteFailure(&introspect.Failure{Tier: 1, Code: "not-configured-separately", Message: message[:min(len(message), 1000)]})
	}
	return err
}

func (c *configuration) execute() error {
	if !sandbox.Available() {
		// With proot, build-tracer can't tell which files get opened.
		return refusal("the worker doesn't support user namespaces")
	}
	// Integration commands of other elements could use some as well.
	if err := files.Copy(c.Converter, c.Directory+"/build-tracer"); err != nil {
		return err
	}
	c.Hooks.StageDependencies = c.stageDependencies
	c.Hooks.AddSources = c.addKeptSources
	c.Hooks.Run = func(command string, environment map[string]string, directory string) error {
		return c.Run(command, environment, directory, c.TrackMarked())
	}
	if err := c.StageForCommands(); err != nil {
		// Integration commands can use placeholders as well.
		if needed, neededErr := c.ReportNeeded(); needed || neededErr != nil {
			return neededErr
		}
		return err
	}
	var err error
	if c.root, err = c.SourceRoot(); err != nil {
		return err
	}
	if c.before, err = c.snapshot(); err != nil {
		return err
	}
	if err := c.listElsewhere(); err != nil {
		return err
	}
	if c.started, err = c.now(); err != nil {
		return err
	}
	c.Log("Listed files")
	failure := c.runCommands()
	c.Log("Ran commands")
	if err := c.CollectMessages(nil); err != nil {
		return err
	}
	c.Stage.Forget()
	changes, written, err := c.changes()
	if err != nil {
		return err
	}
	c.Log("Found changes")
	// Either is why commands may fail, but don't need to.
	needsContents, err := c.reportContents()
	if err != nil {
		return err
	}
	if needed, err := c.ReportNeeded(); needed || needsContents || err != nil {
		return err
	}
	if failure != nil {
		return refusal("a command failed: " + failure.Error())
	}
	if err := c.checkElsewhere(); err != nil {
		return err
	}
	return c.write(changes, written)
}

// now returns the time according to the file system.
func (c *configuration) now() (int64, error) {
	name := c.Directory + "/started"
	if err := os.WriteFile(name, nil, 0o644); err != nil {
		return 0, err
	}
	info, err := os.Stat(name)
	if err != nil {
		return 0, err
	}
	return info.ModTime().UnixNano(), nil
}

// stageDependencies adds the headers that an earlier attempt turned out to need, or that
// the project mentions.
func (c *configuration) stageDependencies() error {
	if err := c.StageDependencies(); err != nil || c.Options.Headers == "" {
		return err
	}
	var headers map[string]string
	if err := pyjson.ReadFile(c.Options.Headers+"/index.json", &headers); err != nil {
		return err
	}
	for name, file := range headers {
		name = pyjson.Decode(name)
		element, header, _ := strings.Cut(strings.TrimPrefix(name, "//"), "//")
		for _, location := range c.Element.Layout {
			for _, other := range location.Elements {
				if other != element {
					continue
				}
				full, err := c.Stage.Locate(strings.TrimRight(location.Directory, "/") + "/" + header)
				if err != nil {
					return err
				}
				// Another element may have replaced it, or this has the actual artifact.
				data, err := os.ReadFile(full)
				if err != nil || string(data) != artifact.Marker+name+"\n" {
					continue
				}
				if err := errors.Join(os.Remove(full), files.CopyContents(c.Options.Headers+"/"+file, full)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (c *configuration) addKeptSources(root string) error {
	_, err := AddKept(c.Options.Kept, root, c.Output)
	return err
}

// AddKept adds the files in a directory to the sources, and writes their names to
// kept.json in the output.
func AddKept(kept, root, output string) ([]string, error) {
	names := []string{}
	if err := files.Visit(kept, func(name string, _ fs.DirEntry) error {
		names = append(names, name)
		return files.CopyContents(kept+"/"+name, root+"/"+name)
	}); err != nil {
		return nil, err
	}
	return names, pyjson.WriteFile(output+"/kept.json", names)
}

func (c *configuration) runCommands() error {
	if err := os.Mkdir(c.Directory+"/ld", 0o755); err != nil {
		return err
	}
	if err := c.WrapLinkers(); err != nil {
		return err
	}
	environment := introspect.WithLinkers(artifact.Environment(c.Element.Public))
	for _, command := range c.Element.Commands[:c.Options.Element.Configure] {
		if err := c.Hooks.Run(command, environment, c.Element.Directory); err != nil {
			return err
		}
	}
	return nil
}

func (c *configuration) reportContents() (bool, error) {
	read, err := c.Marked()
	if err != nil {
		return false, err
	}
	for name := range read {
		c.contents[name] = true
	}
	lists := map[string]map[string]bool{"headers": {}, "sources": {}}
	for name := range c.contents {
		if program := integrated.FindString(name); program != "" {
			c.Needed[program] = true
		} else if strings.HasPrefix(name, "//") {
			lists["headers"][name] = true
		} else {
			lists["sources"][name] = true
		}
	}
	for kind, names := range lists {
		if len(names) > 0 {
			if err := pyjson.WriteFile(c.Output+"/needed_"+kind+".json", artifact.SortedKeys(names)); err != nil {
				return false, err
			}
		}
	}
	return len(c.contents) > 0, nil
}

func (c *configuration) snapshot() (map[string]state, error) {
	contents, err := bstbuild.Snapshot(c.root)
	if err != nil {
		return nil, err
	}
	result := map[string]state{}
	for name, content := range contents {
		_, link := content.Target()
		result[name] = state{content, !link && narrow.IsExecutable(c.root+"/"+name)}
	}
	return result, nil
}

// changes returns what commands changed, and the names of regular files that they wrote.
func (c *configuration) changes() (*Changes, []string, error) {
	after, err := c.snapshot()
	if err != nil {
		return nil, nil, err
	}
	result := &Changes{Copies: map[string]string{}, Deleted: []string{}, Directories: []string{}, Links: map[string]string{}}
	for _, name := range artifact.SortedKeys(c.before) {
		if _, ok := after[name]; !ok {
			result.Deleted = append(result.Deleted, name)
		}
	}
	var written []string
	for _, name := range artifact.SortedKeys(after) {
		current := after[name]
		if previous, ok := c.before[name]; ok && previous == current || unused.MatchString(name) {
			continue
		}
		if target, ok := current.content.Target(); ok {
			result.Links[name] = target
			continue
		}
		data, err := os.ReadFile(c.root + "/" + name)
		if err != nil {
			return nil, nil, err
		}
		if original := copyOf(data); original != "" && !current.executable {
			result.Copies[name] = original
			continue
		}
		// Commands don't need to read one to append to it, or to make it executable.
		for _, match := range marked.FindAllSubmatch(data, -1) {
			c.contents[string(match[1])] = true
		}
		written = append(written, name)
	}
	return result, written, artifact.Walk(c.root, func(name string, entry fs.DirEntry) error {
		if !entry.IsDir() {
			return nil
		}
		if entry.Name() == ".git" {
			return filepath.SkipDir
		}
		if !unused.MatchString(name) && !artifact.IsDirectory(c.Sources+"/tree/"+name) {
			result.Directories = append(result.Directories, name)
		}
		return nil
	})
}

// copyOf returns the name of the source that a file is a copy of, if that has a marker.
func copyOf(data []byte) string {
	match := marked.FindSubmatchIndex(data)
	if match == nil || match[0] != 0 || match[1] != len(data) {
		return ""
	}
	name := string(data[match[2]:match[3]])
	// The result can't refer to files of other elements.
	if strings.HasPrefix(name, "//") || strings.HasPrefix(name, bstbuild.IntegrationPrefix) {
		return ""
	}
	return name
}

// elsewhere calls a function for all directories of the sandbox but the ones that commands
// may change, with what these have.
func (c *configuration) elsewhere(visit func(directory string, entries []fs.DirEntry) error) error {
	skip := map[string]bool{}
	for _, name := range []string{"/dev", "/proc", "/tmp", c.Element.BuildRoot} {
		directory, err := c.Stage.Directory(name)
		if err != nil {
			return err
		}
		skip[c.Stage.Root+"/"+directory] = true
	}
	var walk func(directory string) error
	walk = func(directory string) error {
		entries, err := os.ReadDir(directory)
		if err != nil {
			return err
		}
		// Python stores what it compiled there.
		entries = slices.DeleteFunc(entries, func(entry fs.DirEntry) bool { return entry.Name() == "__pycache__" })
		if err := visit(directory, entries); err != nil {
			return err
		}
		for _, entry := range entries {
			if full := directory + "/" + entry.Name(); entry.IsDir() && !skip[full] {
				if err := walk(full); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return walk(c.Stage.Root)
}

func namesOf(entries []fs.DirEntry) string {
	var names strings.Builder
	for _, entry := range entries {
		names.WriteString(entry.Name() + "\n")
	}
	return names.String()
}

// listElsewhere remembers which files there are that aren't sources.
func (c *configuration) listElsewhere() error {
	c.present = map[string]string{}
	return c.elsewhere(func(directory string, entries []fs.DirEntry) error {
		c.present[directory] = namesOf(entries)
		return nil
	})
}

// checkElsewhere refuses if commands changed files that are not sources. It doesn't matter if
// one was there in the meantime, so this doesn't look at the times of directories.
func (c *configuration) checkElsewhere() error {
	return c.elsewhere(func(directory string, entries []fs.DirEntry) error {
		if names, ok := c.present[directory]; !ok || names != namesOf(entries) {
			return refusal("commands change " + strings.TrimPrefix(directory, c.Stage.Root))
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			if err := c.checkTime(directory + "/" + entry.Name()); err != nil {
				return err
			}
		}
		return nil
	})
}

func (c *configuration) checkTime(full string) error {
	info, err := os.Lstat(full)
	if err != nil {
		return err
	}
	changed := info.ModTime().UnixNano()
	// Other builds may add links to a file at the same time.
	if status, ok := info.Sys().(*syscall.Stat_t); ok && status.Nlink == 1 {
		changed = max(changed, status.Ctim.Nano())
	}
	if changed > c.started {
		return refusal("commands change " + strings.TrimPrefix(full, c.Stage.Root))
	}
	return nil
}

func (c *configuration) write(changes *Changes, written []string) error {
	for _, name := range written {
		if compiled, err := binaries.IsCompiled(c.root + "/" + name); err != nil {
			return err
		} else if compiled {
			return refusal(fmt.Sprintf("commands build %s", name))
		}
	}
	for _, name := range written {
		if err := files.Copy(c.root+"/"+name, c.Output+"/tree/"+name); err != nil {
			return err
		}
	}
	return pyjson.WriteFile(c.Output+"/changes.json", map[string]any{
		"copies": changes.Copies, "deleted": changes.Deleted, "directories": changes.Directories, "links": changes.Links,
	})
}

func readChanges(name string) (*Changes, error) {
	result := &Changes{}
	if err := pyjson.ReadFile(name, result); err != nil {
		return nil, err
	}
	for _, m := range []*map[string]string{&result.Copies, &result.Links} {
		decoded := map[string]string{}
		for key, value := range *m {
			decoded[pyjson.Decode(key)] = pyjson.Decode(value)
		}
		*m = decoded
	}
	for _, list := range [][]string{result.Deleted, result.Directories} {
		for i := range list {
			list[i] = pyjson.Decode(list[i])
		}
	}
	return result, nil
}

// Apply adds what configuring wrote to the sources. It returns the names of those that
// got copied, and of files that are complete.
func Apply(result, root string) (copied, written map[string]bool, err error) {
	changes, err := readChanges(result + "/changes.json")
	if err != nil {
		return nil, nil, err
	}
	copied, written = map[string]bool{}, map[string]bool{}
	for _, name := range changes.Directories {
		if err := os.MkdirAll(root+"/"+name, 0o755); err != nil {
			return nil, nil, err
		}
	}
	// Do this first, as commands may have moved the original.
	for name, source := range changes.Copies {
		copied[source] = true
		if err := files.Copy(root+"/"+source, root+"/"+name); err != nil {
			return nil, nil, err
		}
	}
	for _, name := range changes.Deleted {
		if err := remove(root + "/" + name); err != nil {
			return nil, nil, err
		}
	}
	if err := files.Visit(result+"/tree", func(name string, _ fs.DirEntry) error {
		written[name] = true
		return errors.Join(remove(root+"/"+name), files.Copy(result+"/tree/"+name, root+"/"+name))
	}); err != nil {
		return nil, nil, err
	}
	for name, target := range changes.Links {
		full := root + "/" + name
		if err := errors.Join(remove(full), os.MkdirAll(path.Dir(full), 0o755), os.Symlink(target, full)); err != nil {
			return nil, nil, err
		}
	}
	// Make shouldn't consider any of these outdated. Bonanza may not retain their times.
	return copied, written, files.SetTimes(root)
}

func remove(full string) error {
	if err := os.Remove(full); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
