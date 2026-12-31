package main

import (
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/buildfile"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// useIntrospection adds the BUILD files that a converter for a build system wrote.
func (c *conversion) useIntrospection() error {
	if err := c.stageSources(); err != nil {
		return err
	}
	if err := buildfile.DeleteForeign("."); err != nil {
		return err
	}
	if err := deleteAbsoluteLinks(); err != nil {
		return err
	}
	if changed := c.Introspection + "/changed"; artifact.Exists(changed) {
		if err := copyContents(changed, "."); err != nil {
			return err
		}
	}
	var buildFiles map[string]string
	if err := pyjson.ReadFile(c.Introspection+"/build_files.json", &buildFiles); err != nil {
		return err
	}
	for directory, content := range buildFiles {
		if err := write(directory+"/"+buildfile.Name, content); err != nil {
			return err
		}
	}
	var report struct {
		Targets    []string `json:"targets"`
		Exports    []export `json:"exports"`
		Headers    []string `json:"headers"`
		Refused    []any    `json:"refused"`
		Idiom      []any    `json:"not_idiomatic"`
		Unresolved []any    `json:"unresolved"`
		// Tests are the ones that there is no rule for.
		Tests        []any    `json:"refused_tests"`
		NotInstalled []string `json:"not_installed"`
	}
	if err := pyjson.ReadFile(c.Introspection+"/report.json", &report); err != nil {
		return err
	}
	var deps []string
	for _, name := range report.Headers {
		deps = append(deps, "@"+c.Repositories[name]+"//:installed_headers")
	}
	if err := c.adjustBuildFiles(deps); err != nil {
		return err
	}
	c.converted = report.Targets
	if len(c.converted) == 0 {
		var err error
		if c.converted, err = compiledTargets(); err != nil {
			return err
		}
	}
	for _, e := range report.Exports {
		if e["kind"] != "executable" {
			e[label] = "@" + c.Repository + stringOf(e, label)
			c.exports = append(c.exports, e)
		}
	}
	c.report["status"], c.report["converter"] = "converted", c.Converter
	c.report["refused"], c.report["unresolved"] = append([]any{}, report.Refused...), append([]any{}, report.Unresolved...)
	if len(report.Tests) > 0 {
		c.report["refused_tests"] = report.Tests
	}
	for _, name := range report.NotInstalled {
		if !strings.HasPrefix(name, "//") {
			name = "//:" + name
		}
		// Projects can install programs in other ways than their build system knows of.
		if !c.installs(name) {
			c.notInstalled[name] = true
		}
	}
	if report.Idiom != nil {
		c.report["not_idiomatic"] = report.Idiom
	}
	if len(report.Refused) > 0 {
		c.report["status"] = "partially converted"
	}
	return nil
}

func (c *conversion) adjustBuildFiles(deps []string) error {
	directories, err := buildfile.Directories(".")
	if err != nil {
		return err
	}
	for _, directory := range directories {
		name := directory + "/" + buildfile.Name
		lines, err := buildfile.Read(name)
		if err != nil {
			return err
		}
		if err := addHeaders(lines, deps); err != nil {
			return err
		}
		if err := lines.WriteHeaders(directory); err != nil {
			return err
		}
		if err := lines.UseSandbox("sandbox_" + strings.TrimPrefix(c.Repository, "bst_")); err != nil {
			return err
		}
		if err := lines.Write(name); err != nil {
			return err
		}
	}
	return nil
}

// copyContents copies a directory, with files in place of symlinks.
func copyContents(from, to string) error {
	return artifact.Walk(from, func(name string, entry fs.DirEntry) error {
		source, target := from+"/"+name, to+"/"+name
		if artifact.IsDirectory(source) {
			if err := os.MkdirAll(target, 0o755); err != nil || entry.IsDir() {
				return err
			}
			return copyContents(source, target)
		}
		return files.Copy(source, target)
	})
}

var compiledRule = regexp.MustCompile(`(?m)^(?:cc_(?:binary|library|shared_library)|py_library)\(\n    name = "([^"]+)"`)

// compiledTargets returns labels of all libraries and programs, except for tests.
func compiledTargets() ([]string, error) {
	directories, err := buildfile.Directories(".")
	if err != nil {
		return nil, err
	}
	var result []string
	for _, directory := range directories {
		data, err := os.ReadFile(directory + "/" + buildfile.Name)
		if err != nil {
			return nil, err
		}
		if directory == "." {
			directory = ""
		}
		// This includes the first line, as if there was another one before it.
		for _, rule := range strings.Split("\n"+string(data), "\n)\n") {
			match := compiledRule.FindStringSubmatch(rule)
			// What only the package itself can use gets built if it does.
			if match != nil && !strings.Contains(rule, `"manual"`) && !strings.Contains(rule, "//visibility:private") {
				result = append(result, "//"+directory+":"+match[1])
			}
		}
	}
	slices.Sort(result)
	return result, nil
}

var compiles = regexp.MustCompile(`\Acc_(binary|library|test)\(\n\z`)

// addHeaders provides the headers that elements install, which CMake finds in /usr/include.
func addHeaders(lines buildfile.Lines, deps []string) error {
	return lines.Rules(func(begin, end int) error {
		if !compiles.MatchString(lines[begin]) || lines[end] != ")\n" {
			return nil
		}
		rule := strings.Join(lines[begin:end], "")
		var missing []string
		for _, dep := range deps {
			if !strings.Contains(rule, `"`+dep+`"`) {
				missing = append(missing, dep)
			}
		}
		if len(missing) > 0 {
			lines.AddTo(begin, end, "deps", missing...)
		}
		return nil
	})
}

// deleteAbsoluteLinks is for symlinks like ones to /dev/null: Bonanza copies what these
// refer to, which fails.
func deleteAbsoluteLinks() error {
	return artifact.Walk(".", func(name string, entry fs.DirEntry) error {
		if entry.Type()&fs.ModeSymlink == 0 {
			return nil
		}
		target, err := os.Readlink(name)
		if err != nil || !path.IsAbs(target) {
			return err
		}
		return os.Remove(name)
	})
}

func write(name, content string) error {
	if err := os.MkdirAll(path.Dir(name), 0o755); err != nil {
		return err
	}
	return os.WriteFile(name, []byte(content), 0o644)
}
