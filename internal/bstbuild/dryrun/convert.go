package dryrun

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/binaries"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/introspect"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/testrun"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/units"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// generated is what compiler-stand-in writes instead of the output of a tool that
// generates code.
const generated = "compiler-stand-in needs the contents of"

var (
	target  = regexp.MustCompile(`(?m)^cc_\w+\(\n    name = "([^"]+)"`)
	objects = regexp.MustCompile(`_objects_\d+\z`)
	recipe  = units.Markers
)

// convertRecording runs convert-element-trace.
func (d *dryRun) convertRecording() error {
	if err := d.restoreRecorded(); err != nil {
		return err
	}
	if _, err := d.addExportedSymbols(); err != nil {
		return err
	}
	if err := d.findWanted(); err != nil {
		return err
	}
	if err := d.writeTrace(); err != nil {
		return err
	}
	environment, err := d.buildEnvironment()
	if err != nil {
		return err
	}
	if err := errors.Join(
		pyjson.WriteFile(d.Directory+"/imports.json", d.Dependencies.Manifest()),
		pyjson.WriteFile(d.Directory+"/environment.json", environment),
		os.Mkdir(d.Directory+"/files", 0o755),
	); err != nil {
		return err
	}
	arguments := []string{
		"--trace", d.Directory + "/trace",
		"--built-tree", d.root,
		"--build-environment", d.Directory + "/environment.json",
		"--imports-manifest", d.Directory + "/imports.json",
		"--bazel-package-path", d.Options.PackagePath,
		"--out-build", d.Directory + "/files/BUILD.bazel",
		"--out-exports", d.Directory + "/exports.json",
		"--out-report", d.Directory + "/refused.json",
		"--audit-bazel-idiom-report", d.Directory + "/idiom.json",
		"--out-targets", d.Directory + "/targets.json",
		"--stand-ins", d.Directory + "/state/stand_ins",
		"--original-sources", d.Sources + "/tree",
		"--out-needed-sources", d.Directory + "/needed_sources.json",
	}
	for i := range d.commands {
		arguments = append(arguments, fmt.Sprintf("--processes=%s/%d.processes", d.Temporary(), i))
	}
	if d.Options.Profile {
		arguments = append(arguments, "--out-profile", d.Output+"/profile.json")
	}
	if d.Options.Tests {
		arguments = append(arguments, "--tests", d.Directory+"/state/"+testrun.RunsFile, "--out-tests", d.Directory+"/tests.json")
	}
	status, err := d.runConverter(arguments)
	if err != nil {
		return err
	}
	if err := os.WriteFile(d.Directory+"/status", []byte(strconv.Itoa(status)), 0o644); err != nil || status != 0 {
		return err
	}
	return d.writeReport()
}

func (d *dryRun) runConverter(arguments []string) (int, error) {
	log, err := os.Create(d.Directory + "/log")
	if err != nil {
		return 0, err
	}
	defer log.Close()
	command := exec.Command(d.sibling("convert-element-trace"), arguments...)
	command.Stdout, command.Stderr = log, log
	err = command.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), nil
	}
	return 0, err
}

func (d *dryRun) writeReport() error {
	data, err := os.ReadFile(d.Directory + "/files/BUILD.bazel")
	if err != nil {
		return err
	}
	targets := []string{}
	for _, match := range target.FindAllSubmatch(data, -1) {
		if name := string(match[1]); name != "internal_headers" && !objects.MatchString(name) {
			targets = append(targets, "//:"+name)
		}
	}
	var refused, idiom any
	if err := errors.Join(
		pyjson.ReadFile(d.Directory+"/refused.json", &refused),
		pyjson.ReadFile(d.Directory+"/idiom.json", &idiom),
	); err != nil {
		return err
	}
	report := map[string]any{"targets": targets, "refused": refused, "not_idiomatic": idiom}
	if d.Options.Tests {
		var tests any
		if err := pyjson.ReadFile(d.Directory+"/tests.json", &tests); err != nil {
			return err
		}
		report["refused_tests"] = tests
	}
	return pyjson.WriteFile(d.Directory+"/report.json", report)
}

// restoreRecorded adds the files that commands deleted, and empties those with compiled code.
func (d *dryRun) restoreRecorded() error {
	recorded := d.recording() + "/files"
	if err := files.Visit(recorded, func(name string, _ fs.DirEntry) error {
		if artifact.Exists(d.root + "/" + name) {
			return nil
		}
		return files.CopyContents(recorded+"/"+name, d.root+"/"+name)
	}); err != nil {
		return err
	}
	var changes struct {
		Compiled []string `json:"compiled"`
	}
	if err := pyjson.ReadFile(d.recording()+"/changes.json", &changes); err != nil {
		return err
	}
	d.recipes = map[string]string{}
	for _, name := range changes.Compiled {
		full := d.root + "/" + pyjson.Decode(name)
		if !artifact.IsFile(full) {
			continue
		}
		recipes, err := recipesOf(full)
		if err != nil {
			return err
		}
		d.recipes[pyjson.Decode(name)] = recipes
		if err := os.Truncate(full, 0); err != nil {
			return err
		}
	}
	return nil
}

func (d *dryRun) writeTrace() error {
	file, err := os.Create(d.Directory + "/trace")
	if err != nil {
		return err
	}
	defer file.Close()
	if err := d.eachTrace(func(trace []byte) error {
		_, err := file.Write(trace)
		return err
	}); err != nil {
		return err
	}
	names, err := lines(d.Directory + "/state/opened")
	if err != nil {
		return err
	}
	for _, name := range names {
		if _, err := fmt.Fprintf(file, "openat(AT_FDCWD, \"%s\", O_RDONLY) = ?\n", name); err != nil {
			return err
		}
	}
	return file.Close()
}

// buildEnvironment returns what convert-element-trace needs to know about it.
func (d *dryRun) buildEnvironment() (map[string]any, error) {
	var reads map[string]map[string]string
	if err := pyjson.ReadFile(d.recording()+"/reads.json", &reads); err != nil {
		return nil, err
	}
	wanted := map[string]bool{}
	for _, name := range d.wanted {
		if name != "" {
			wanted[name] = true
		}
	}
	headers := []any{}
	prefix := strings.TrimSuffix(d.Options.PackagePath, d.Options.Repository)
	for _, name := range artifact.SortedKeys(reads) {
		repository := d.Options.Repositories[name]
		if repository == "" {
			continue
		}
		used := map[string]string{}
		for read, installed := range reads[name] {
			if introspect.Headers.MatchString("/" + installed) {
				used[pyjson.Decode(read)] = pyjson.Decode(installed)
			}
		}
		if len(used) > 0 {
			headers = append(headers, map[string]any{
				"files": used,
				"label": "@" + repository + "//:installed_headers",
				"root":  prefix + repository + "/conversion/installed",
			})
		}
	}
	systemLibraries, err := d.systemLibraries()
	if err != nil {
		return nil, err
	}
	installed, err := d.installedLibraries()
	if err != nil {
		return nil, err
	}
	copts := d.Options.ToolchainCopts
	if copts == nil {
		copts = []string{}
	}
	return map[string]any{
		"headers":        headers,
		"installed":      installed,
		"public_headers": ":installed_headers",
		// Actions have a sandbox of their own.
		"rules_root":       d.Element.BuildRoot,
		"shared_libraries": true,
		"wanted":           artifact.SortedKeys(wanted),
		"source_root":      d.Element.BuildRoot,
		"system_libraries": systemLibraries,
		"toolchain_copts":  copts,
		"without_libc":     d.Options.WithoutLibc,
	}, nil
}

// systemLibraries returns those of the toolchain. The trace only has them if a program
// got linked.
func (d *dryRun) systemLibraries() ([]string, error) {
	result := map[string]bool{}
	for _, location := range d.Element.Layout {
		for _, name := range location.Elements {
			if _, ok := d.Options.Repositories[name]; ok {
				continue
			}
			a := d.Artifacts[name]
			paths, err := a.Files()
			if err != nil {
				return nil, err
			}
			for _, file := range slices.Concat(paths, artifact.SortedKeys(a.Links)) {
				if library := bstbuild.LibraryName(file); library != "" && library != "c" && library != "gcc" && library != "gcc_s" {
					result[library] = true
				}
			}
		}
	}
	return artifact.SortedKeys(result), nil
}

// installedLibraries returns the paths of libraries that got installed, with what these
// are links to.
func (d *dryRun) installedLibraries() (map[string]string, error) {
	root, err := d.InstallRoot()
	if err != nil {
		return nil, err
	}
	result := map[string]string{}
	return result, artifact.Walk(root, func(name string, _ fs.DirEntry) error {
		if bstbuild.LibraryName(name) == "" || introspect.NotLinked.MatchString(name) {
			return nil
		}
		resolved := artifact.Follow(root, name)
		if !artifact.IsFile(root + "/" + resolved) {
			return nil
		}
		if resolved == name {
			result[name] = ""
		} else {
			result[name] = "/" + resolved
		}
		return nil
	})
}

// inputs returns the names of files that the stand-in would link to create a file, if
// that is a placeholder.
func (d *dryRun) inputs(data []byte) ([]string, error) {
	match := recipe.FindSubmatch(data)
	if match == nil {
		return nil, nil
	}
	var contents struct {
		Linker string `json:"linker"`
		Inputs map[string]struct {
			Path string `json:"path"`
		} `json:"inputs"`
	}
	if err := pyjson.ReadFile(d.Directory+"/state/recipes/"+string(match[1]), &contents); err != nil {
		return nil, err
	}
	var result []string
	if contents.Linker != "" {
		for _, key := range artifact.SortedKeys(contents.Inputs) {
			result = append(result, path.Base(contents.Inputs[key].Path))
		}
	}
	return result, nil
}

// writeInterface writes what got installed, with empty files for compiled code.
func (d *dryRun) writeInterface() error {
	d.Stage.Forget()
	result, err := d.CollectInstalled()
	if err != nil {
		return err
	}
	lacking := map[string]string{}
	for name := range d.narrowed {
		data, err := os.ReadFile(d.Sources + "/tree/" + name)
		if err != nil {
			return err
		}
		if lacking[string(data)] != "" {
			name = ambiguous
		}
		lacking[string(data)] = name
	}
	installed, err := result.Files()
	if err != nil {
		return err
	}
	inputs, names := map[string][]string{}, map[string]string{}
	builders, err := d.builders()
	if err != nil {
		return err
	}
	for _, name := range installed {
		full := result.Directory + "/files/" + name
		if isCompiled, err := binaries.IsCompiled(full); err != nil {
			return err
		} else if isCompiled {
			err = d.addCompiled(result, inputs, name, full)
			if err != nil {
				return err
			}
			if err := builders.add(result, name); err != nil {
				return err
			}
		} else if err := replaceInFile(full, libtoolLine, ""); err != nil {
			return err
		} else if data, err := readUncompressed(full); err != nil {
			return err
		} else if source := lacking[string(data)]; source == "" && !bytes.Contains(data, []byte(generated)) {
			continue
		} else {
			// The stand-in for a tool wrote it, or it is one of the sources. It may
			// have been compressed since.
			result.Placeholders[name] = "file"
			label := builders.all[d.wanted[string(data)]]
			if source != "" && source != ambiguous {
				label = "//:" + source
			}
			if label != "" {
				result.Targets[name] = label
			}
		}
		if err := os.Truncate(full, 0); err != nil {
			return err
		}
		names[path.Base(name)] = name
	}
	if err := addNeeded(result, inputs, names); err != nil {
		return err
	}
	var buildFiles map[string]string
	if err := pyjson.ReadFile(d.Output+"/build_files.json", &buildFiles); err != nil {
		return err
	}
	return d.FinishInterface(result, buildFiles)
}

func (d *dryRun) addCompiled(result *introspect.Interface, inputs map[string][]string, name, full string) error {
	data, err := os.ReadFile(full)
	if err != nil {
		return err
	}
	result.Placeholders[name] = kindOf(name, data)
	inputs[name], err = d.inputs(data)
	return err
}

// kindOf returns the kind of a placeholder for compiled code.
func kindOf(name string, data []byte) string {
	if strings.Contains(name, "/debug/") {
		return "file"
	}
	// Libraries that can be executed as well have a name that tells what they are.
	if bstbuild.LibraryName(name) == "" && binaries.IsProgram(data) {
		return "program"
	}
	return "library"
}

// addNeeded determines which libraries of the element others use, given the path of
// placeholders by the name of the file.
func addNeeded(result *introspect.Interface, inputs map[string][]string, names map[string]string) error {
	a, err := artifact.Load(result.Directory)
	if err != nil {
		return err
	}
	// Libraries by all names that they got installed with.
	for _, link := range artifact.SortedKeys(a.Links) {
		target := a.Resolve(link)
		if _, exists := names[path.Base(link)]; result.Placeholders[target] != "" && !exists {
			names[path.Base(link)] = target
		}
	}
	for name, others := range inputs {
		for _, input := range others {
			other := names[input]
			if other != "" && other != name && !slices.Contains(result.Needed[name], other) {
				result.Needed[name] = append(result.Needed[name], other)
			}
		}
	}
	return nil
}

// ambiguous takes the place of the name of a source, if others have the same contents.
const ambiguous = "*"

// readUncompressed returns what a file has, also if that got compressed.
func readUncompressed(name string) ([]byte, error) {
	data, err := os.ReadFile(name)
	if err != nil || !bytes.HasPrefix(data, []byte("\x1f\x8b")) {
		return data, err
	}
	reader, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return data, nil
	}
	uncompressed, err := io.ReadAll(reader)
	if err != nil {
		return data, nil
	}
	return uncompressed, nil
}
