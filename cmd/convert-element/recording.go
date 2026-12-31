package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/patterns"
	"github.com/sstriker/buildstream-bazel/internal/buildfile"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

var (
	// leftover matches what build systems write, and is of no use to the converted project.
	leftover        = patterns.Full(`.*\.(l?o|l?a|d|P?lo|Po|Plo|status|rmeta)|config\.log|config\.cache|\.ninja_\w+`)
	convertedTarget = regexp.MustCompile(`(?m)^(?:cc_\w+|rust_(?:binary|shared_library|static_library))\(\n    name = "([^"]+)"`)
	objectsTarget   = regexp.MustCompile(`_objects_\d+\z`)
)

// changes is what a build did to the sources. See internal/bstbuild/record.go.
type changes struct {
	Deleted []string `json:"deleted"`
	// Compiled are files with compiled code, of which there are no contents.
	Compiled []string          `json:"compiled"`
	Links    map[string]string `json:"links"`
}

func readChanges(name string) (*changes, error) {
	c := &changes{}
	if err := pyjson.ReadFile(name, c); err != nil {
		return nil, err
	}
	decode := func(names []string) []string {
		result := make([]string, 0, len(names))
		for _, name := range names {
			result = append(result, pyjson.Decode(name))
		}
		return result
	}
	links := map[string]string{}
	for name, target := range c.Links {
		links[pyjson.Decode(name)] = pyjson.Decode(target)
	}
	return &changes{decode(c.Deleted), decode(c.Compiled), links}, nil
}

func (c *conversion) useRecording() error {
	c.report["converter"] = "trace"
	if c.Refusal != nil {
		c.report["refused_by_"+c.Converter] = c.Refusal
	}
	if err := c.stageSources(); err != nil {
		return err
	}
	if err := buildfile.DeleteForeign("."); err != nil {
		return err
	}
	build, err := readChanges(c.Recording + "/changes.json")
	if err != nil {
		return err
	}
	if err := c.replay(build); err != nil {
		return err
	}
	if err := buildfile.DeleteForeign("."); err != nil {
		return err
	}
	if err := c.convertTrace(); err != nil {
		return err
	}
	if err := c.deleteLeftovers(build); err != nil {
		return err
	}
	return c.reportConverted()
}

// replay applies what the build did to the sources, with empty files for compiled code.
func (c *conversion) replay(build *changes) error {
	for _, name := range build.Deleted {
		if artifact.Exists(name) {
			if err := os.Remove(name); err != nil {
				return err
			}
		}
	}
	// Builds may create files by way of links to directories, like that of alsa-lib.
	if err := c.copyRecorded(func(name string) bool { return !isBelow(name, build.Links) }); err != nil {
		return err
	}
	for _, name := range build.Compiled {
		if _, err := os.Stat(name); err == nil {
			continue
		}
		if err := write(name, ""); err != nil {
			return err
		}
	}
	for _, name := range artifact.SortedKeys(build.Links) {
		if err := c.replayLink(name, build.Links[name]); err != nil {
			return err
		}
	}
	here, err := filepath.EvalSymlinks(".")
	if err == nil {
		here, err = filepath.Abs(here)
	}
	if err != nil {
		return err
	}
	return c.copyRecorded(func(name string) bool { return !artifact.Exists(name) && isInside(here, name, build.Links) })
}

func (c *conversion) replayLink(name, target string) error {
	if artifact.Exists(name) {
		return nil
	}
	directory := path.Dir(name)
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return err
	}
	root := strings.TrimRight(c.Element.BuildRoot, "/") + "/"
	if strings.HasPrefix(target, root) {
		var err error
		if target, err = filepath.Rel(directory, strings.TrimPrefix(path.Clean(target), root)); err != nil {
			return err
		}
	}
	return os.Symlink(target, name)
}

func (c *conversion) copyRecorded(selected func(string) bool) error {
	return files.Visit(c.Recording+"/files", func(name string, _ fs.DirEntry) error {
		if !selected(name) {
			return nil
		}
		return files.CopyContents(c.Recording+"/files/"+name, name)
	})
}

func isBelow(name string, links map[string]string) bool {
	for name != "." {
		name = path.Dir(name)
		if _, ok := links[name]; ok {
			return true
		}
	}
	return false
}

// isInside returns whether links to directories of the project lead to a path.
func isInside(root, name string, links map[string]string) bool {
	for name != "." {
		name = path.Dir(name)
		if _, ok := links[name]; !ok {
			continue
		}
		actual, err := filepath.EvalSymlinks(root + "/" + name)
		if err != nil || !artifact.IsDirectory(actual) || !strings.HasPrefix(actual+"/", root+"/") {
			return false
		}
	}
	return true
}

func (c *conversion) deleteLeftovers(build *changes) error {
	for _, name := range build.Compiled {
		if info, err := os.Stat(name); err == nil && info.Size() == 0 {
			if err := os.Remove(name); err != nil {
				return err
			}
		}
	}
	if err := files.Visit(c.Recording+"/files", func(name string, _ fs.DirEntry) error {
		if leftover.MatchString(path.Base(name)) && artifact.Exists(name) {
			return os.Remove(name)
		}
		return nil
	}); err != nil {
		return err
	}
	// Links may refer to these, to each other, and to other elements.
	for deleted := true; deleted; {
		deleted = false
		for _, name := range artifact.SortedKeys(build.Links) {
			if _, err := os.Stat(name); err == nil || !artifact.Exists(name) {
				continue
			}
			if err := os.Remove(name); err != nil {
				return err
			}
			deleted = true
		}
	}
	return deleteAbsoluteLinks()
}

// buildEnvironment returns the option of the same name of convert-element-trace.
func (c *conversion) buildEnvironment() (map[string]any, error) {
	// For each element, this has the paths that the build read, and what the element
	// installed as that.
	var reads map[string]map[string]string
	if err := pyjson.ReadFile(c.Recording+"/reads.json", &reads); err != nil {
		return nil, err
	}
	headers := []any{}
	for _, name := range artifact.SortedKeys(c.Dependencies) {
		d := c.Dependencies[name]
		used := map[string]string{}
		for read, file := range reads[name] {
			if _, err := os.Stat(d.Path + "/" + installed + "/" + pyjson.Decode(file)); isHeader(read) && err == nil {
				used[read] = file
			}
		}
		if len(used) > 0 {
			headers = append(headers, map[string]any{
				"files": used,
				"label": "@" + d.Repository + "//:installed_headers",
				"root":  d.PackagePath + "/" + installed,
			})
		}
	}
	system := map[string]bool{}
	for _, name := range c.SystemLibraries {
		if name = bstbuild.LibraryName(name); name != "" && name != "c" && name != "gcc" && name != "gcc_s" {
			system[name] = true
		}
	}
	libraries := map[string]string{}
	for name, resolved := range c.artifact.libraries() {
		libraries[name] = ""
		if name != resolved {
			libraries[name] = "/" + resolved
		}
	}
	return map[string]any{
		"headers":          headers,
		"installed":        libraries,
		"public_headers":   ":installed_headers",
		"source_root":      c.Element.BuildRoot,
		"system_libraries": artifact.SortedKeys(system),
		"toolchain_copts":  append([]string{}, c.ToolchainCopts...),
		"without_libc":     c.WithoutLibc,
	}, nil
}

// convertTrace runs convert-element-trace, which writes a BUILD file.
func (c *conversion) convertTrace() error {
	directory, err := os.MkdirTemp("", "trace-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(directory)
	imports := []any{}
	for _, name := range artifact.SortedKeys(c.Dependencies) {
		var manifest struct {
			Elements []any `json:"elements"`
		}
		if err := pyjson.ReadFile(c.Dependencies[name].Path+"/"+exportsFile, &manifest); err != nil {
			return err
		}
		imports = append(imports, manifest.Elements...)
	}
	environment, err := c.buildEnvironment()
	if err != nil {
		return err
	}
	here, err := os.Getwd()
	if err != nil {
		return err
	}
	if err := errors.Join(
		pyjson.WriteFile(directory+"/imports.json", map[string]any{"version": 1, "elements": imports}),
		pyjson.WriteFile(directory+"/environment.json", environment),
		c.joinTraces(directory+"/trace"),
	); err != nil {
		return err
	}
	command := exec.Command(
		c.traceConverter,
		"--trace", directory+"/trace",
		"--built-tree", here,
		"--build-environment", directory+"/environment.json",
		"--imports-manifest", directory+"/imports.json",
		"--bazel-package-path", c.PackagePath,
		"--out-build", buildfile.Name,
		"--out-exports", exportsFile,
		"--out-report", directory+"/refused.json",
		"--audit-bazel-idiom-report", directory+"/idiom.json",
	)
	command.Stdout, command.Stderr = c.log, c.log
	if err := command.Run(); err != nil {
		return fmt.Errorf("convert-element-trace: %w", err)
	}
	var refused, idiom []any
	if err := errors.Join(
		pyjson.ReadFile(directory+"/refused.json", &refused),
		pyjson.ReadFile(directory+"/idiom.json", &idiom),
	); err != nil {
		return err
	}
	c.report["refused"], c.report["not_idiomatic"] = append([]any{}, refused...), append([]any{}, idiom...)
	return nil
}

// joinTraces writes what all commands did to one file.
func (c *conversion) joinTraces(name string) error {
	output, err := os.Create(name)
	if err != nil {
		return err
	}
	defer output.Close()
	for i := range c.Element.Commands {
		trace, err := os.Open(fmt.Sprintf("%s/%d.trace", c.Recording, i))
		if err != nil {
			return err
		}
		_, err = io.Copy(output, trace)
		if err := errors.Join(err, trace.Close()); err != nil {
			return err
		}
	}
	return output.Close()
}

func (c *conversion) reportConverted() error {
	data, err := os.ReadFile(buildfile.Name)
	if err != nil {
		return err
	}
	for _, match := range convertedTarget.FindAllStringSubmatch(string(data), -1) {
		if name := match[1]; !strings.HasPrefix(name, "internal_headers") && !objectsTarget.MatchString(name) {
			c.converted = append(c.converted, name)
		}
	}
	refused := len(c.report["refused"].([]any)) > 0
	switch {
	case len(c.converted) > 0 && refused:
		c.report["status"] = "partially converted"
	case len(c.converted) > 0:
		c.report["status"] = "converted"
	case refused:
		c.report["status"] = "not converted"
	}
	if !artifact.Exists(exportsFile) {
		return nil
	}
	// Have labels refer to this repository, instead of a package in the main one.
	if c.exports, err = readExports(exportsFile); err != nil {
		return err
	}
	for _, e := range c.exports {
		e[label] = "@" + c.Repository + "//:" + strings.TrimPrefix(stringOf(e, label), "//"+c.PackagePath+":")
	}
	return nil
}
