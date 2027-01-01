package dryrun

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/binaries"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/builttree"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/introspect"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/testrun"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/units"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// convertTests is like convertToUnits, for the tree that the tests of the element run in
// instead of what it installs. See the package builttree.
func (d *dryRun) convertTests() error {
	result := &introspect.Interface{
		Directory: d.Output + "/interface", Placeholders: map[string]string{},
		Generated: map[string]string{}, Needed: map[string][]string{}, Targets: map[string]string{},
	}
	// Units may need files that the build deleted. Tests shouldn't see these.
	names, err := d.collectTree(result.Directory)
	if err != nil {
		return err
	}
	if err := d.restoreRecorded(); err != nil {
		return err
	}
	writer, err := d.newWriter()
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := d.addBuilt(writer, result, builttree.Prefix+name); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	uses := map[string]bool{}
	for name, file := range writer.Index.Files {
		if file.Element != "" && bstbuild.LibraryName(name) != "" {
			uses[file.Element] = true
		}
	}
	return errors.Join(writer.Close(), result.Write(artifact.SortedKeys(uses)))
}

// addBuilt is like addInstalled, but leaves objects and static libraries empty. Only
// compiling takes these.
func (d *dryRun) addBuilt(writer *units.Writer, result *introspect.Interface, name string) error {
	full := result.Directory + "/files/" + name
	isCompiled, err := binaries.IsCompiled(full)
	if err != nil {
		return err
	}
	if isCompiled {
		data, err := os.ReadFile(full)
		if err != nil {
			return err
		}
		if units.IsArchive(data) || !binaries.IsLoadable(data) {
			return os.Truncate(full, 0)
		}
	}
	err = d.addInstalled(writer, result, name)
	var changed *changedError
	if errors.As(err, &changed) {
		d.Log("Tests get %s without its code: %v", name, err)
		return nil
	}
	return err
}

// collectTree copies the tree to an artifact, without what tests wrote, and returns the names
// of files.
func (d *dryRun) collectTree(output string) ([]string, error) {
	simulated, err := d.simulated()
	if err != nil {
		return nil, err
	}
	directories, links, times := []string{strings.TrimSuffix(builttree.Prefix, "/")}, map[string]string{}, map[string]time.Time{}
	target := output + "/files/" + builttree.Prefix
	if err := os.MkdirAll(target, 0o755); err != nil {
		return nil, err
	}
	if err := artifact.Walk(d.root, func(name string, entry fs.DirEntry) error {
		full := d.root + "/" + name
		switch {
		case entry.IsDir():
			directories = append(directories, builttree.Prefix+name)
		case simulated[name]:
		case entry.Type()&fs.ModeSymlink != 0:
			links[builttree.Prefix+name], err = os.Readlink(full)
			return err
		case entry.Type().IsRegular():
			info, err := entry.Info()
			if err != nil {
				return err
			}
			times[name] = info.ModTime()
			return files.Copy(full, target+name)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	commands, err := d.testCommands()
	if err != nil {
		return nil, err
	}
	slices.Sort(directories)
	description := &builttree.Description{
		Root: d.Element.BuildRoot, Commands: commands, Environment: artifact.Environment(d.Element.Public), Order: builttree.Order(times),
	}
	return artifact.SortedKeys(times), errors.Join(
		pyjson.WriteFile(output+"/tree.json", map[string]any{"directories": directories, "links": links}),
		pyjson.WriteFile(output+"/public.json", map[string]any{}),
		description.Write(output),
	)
}

// testCommands returns what run-tests found, and the programs that know the tests of projects
// with other build systems. These don't build anything.
func (d *dryRun) testCommands() ([]testrun.Command, error) {
	result := []testrun.Command{}
	list := d.Directory + "/state/" + testrun.CommandsFile
	if artifact.Exists(list) {
		var err error
		if result, err = bstbuild.ReadLines[testrun.Command](list); err != nil {
			return nil, err
		}
	}
	return result, files.Visit(d.root, func(name string, _ fs.DirEntry) error {
		directory := d.Element.BuildRoot + "/" + path.Dir(name)
		switch {
		case path.Base(name) == "CMakeCache.txt" && artifact.Exists(d.root+"/"+path.Dir(name)+"/CTestTestfile.cmake"):
			result = append(result, testrun.Command{Directory: path.Clean(directory), Arguments: []string{"ctest", "--output-on-failure"}})
		case strings.HasSuffix(name, "meson-private/coredata.dat"):
			result = append(result, testrun.Command{Directory: path.Dir(directory), Arguments: []string{"meson", "test", "--no-rebuild", "--print-errorlogs"}})
		}
		return nil
	})
}

// buildStep is a command that a build tool started, with all that it runs.
type buildStep struct {
	// simulated is whether that involves a test that didn't actually run.
	simulated bool
}

// simulated returns the files that the dry run of the tests wrote, but that depend on what a
// program does that only was a placeholder. Others are as good as actual ones, such as code
// that gets generated for a test.
func (d *dryRun) simulated() (map[string]bool, error) {
	result := map[string]bool{}
	runs := d.Directory + "/state/" + testrun.RunsFile
	if !artifact.Exists(runs) {
		return result, nil
	}
	tests, err := bstbuild.ReadLines[testrun.Run](runs)
	if err != nil {
		return nil, err
	}
	processes, err := bstbuild.ReadLines[process](fmt.Sprintf("%s/%d.processes", d.Temporary(), len(d.commands)-1))
	if err != nil {
		return nil, err
	}
	steps := stepsOf(processes)
	for _, r := range tests {
		for i, p := range slices.Backward(processes) {
			if p.Process == r.Process && p.Program != "" && steps[i] != nil {
				steps[i].simulated = true
				break
			}
		}
	}
	type access struct {
		fileAccess
		step *buildStep
	}
	var accesses []access
	for i, p := range processes {
		for _, f := range p.Files {
			accesses = append(accesses, access{f, steps[i]})
		}
	}
	slices.SortFunc(accesses, func(a, b access) int { return int(a.Order - b.Order) })
	for _, a := range accesses {
		switch {
		case a.step == nil:
		case a.Kind == "read":
			a.step.simulated = a.step.simulated || result[a.Path]
		case a.Kind == "write" || a.Kind == "update":
			result[a.Path] = a.step.simulated
		}
	}
	return result, nil
}

// stepsOf returns the step that each process is a part of, if any.
func stepsOf(processes []process) []*buildStep {
	indices := make(map[int]int, len(processes))
	runsTool := make([]bool, len(processes))
	for i := range processes {
		indices[processes[i].ID] = i
	}
	for _, p := range processes {
		if !isBuildTool(p.Program) {
			continue
		}
		for parent, ok := indices[p.Parent]; ok && !runsTool[parent]; parent, ok = indices[processes[parent].Parent] {
			runsTool[parent] = true
		}
	}
	result := make([]*buildStep, len(processes))
	for i, p := range processes {
		parent, ok := indices[p.Parent]
		if !ok {
			continue
		}
		// Parents come first.
		if result[i] = result[parent]; result[i] != nil || p.Program == "" || runsTool[i] || isBuildTool(p.Program) {
			continue
		}
		for ok && processes[parent].Program == "" {
			parent, ok = indices[processes[parent].Parent]
		}
		if ok && isBuildTool(processes[parent].Program) {
			result[i] = &buildStep{}
		}
	}
	return result
}

func isBuildTool(program string) bool {
	return slices.Contains([]string{"gmake", "make", "ninja", "samu"}, filepath.Base(program))
}

// fileAccess is part of what build-tracer tells about a process.
type fileAccess struct {
	Order int64  `json:"order"`
	Path  string `json:"path"`
	Kind  string `json:"kind"`
}

// changedError is for a source that got changed, while only its name was there.
type changedError struct{ name string }

func (e *changedError) Error() string {
	return e.name + " got installed with changes"
}
