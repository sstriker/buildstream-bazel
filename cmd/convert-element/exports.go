package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/patterns"
	"github.com/sstriker/buildstream-bazel/internal/buildfile"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// These are names of attributes of an export.
const (
	label         = "bazel_label"
	cmakeTarget   = "cmake_target"
	linkLibraries = "link_libraries"
)

// installedPrefix is what the names of targets start with that provide files as these got installed.
const installedPrefix = "installed_"

func stringOf(e export, name string) string {
	value, _ := e[name].(string)
	return value
}

// libraryNames returns those that link options refer to an export by.
func libraryNames(e export) []string {
	var result []string
	switch names := e[linkLibraries].(type) {
	case []string:
		result = names
	case []any:
		for _, name := range names {
			if name, ok := name.(string); ok {
				result = append(result, name)
			}
		}
	}
	return result
}

func readExports(name string) ([]export, error) {
	var manifest struct {
		Elements []struct {
			Exports []export `json:"exports"`
		} `json:"elements"`
	}
	if err := pyjson.ReadFile(name, &manifest); err != nil {
		return nil, err
	}
	var result []export
	for _, element := range manifest.Elements {
		result = append(result, element.Exports...)
	}
	return result, nil
}

func isInstalled(e export) bool {
	return strings.Contains(stringOf(e, label), "//:"+installedPrefix)
}

func provides(e export, names map[string]bool) bool {
	return slices.ContainsFunc(libraryNames(e), func(name string) bool { return names[name] })
}

// list returns a list of strings for a BUILD file.
func list(values []string) string {
	quoted := make([]string, 0, len(values))
	for _, value := range values {
		quoted = append(quoted, quote(value))
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

func quote(value string) string {
	data, err := pyjson.Marshal(value)
	if err != nil {
		panic(err) // strings always have a representation
	}
	return string(data)
}

// addInstalled provides anything that did not get converted the way in which it was installed.
func (c *conversion) addInstalled() error {
	if err := c.addInstalledHeaders(); err != nil {
		return err
	}
	if err := c.addInstalledLibraries(); err != nil {
		return err
	}
	// Projects can export the same name for a static and a shared library.
	targets := map[any]bool{}
	for _, e := range c.exports {
		if targets[e[cmakeTarget]] {
			e[cmakeTarget] = strings.TrimPrefix(stringOf(e, label), "@")
		}
		targets[e[cmakeTarget]] = true
	}
	return nil
}

func (c *conversion) addInstalledHeaders() error {
	for name, source := range c.artifact.headers() {
		if err := files.CopyContents(source, installed+"/"+name); err != nil {
			return err
		}
	}
	const main = installed + "/usr/include"
	// Compilers also search the directory of the architecture.
	entries, err := os.ReadDir(main)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	var includes []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), "-linux-gnu") && !strings.HasPrefix(entry.Name(), ".") {
			includes = append(includes, main+"/"+entry.Name())
		}
	}
	includes = append(includes, main)
	directories, err := c.artifact.includeDirectories()
	if err != nil {
		return err
	}
	for _, directory := range directories {
		if directory = installed + "/" + directory; !slices.Contains(includes, directory) {
			includes = append(includes, directory)
		}
	}
	var generated []string
	for _, name := range artifact.SortedKeys(c.artifact.generated) {
		if !isHeader(name) {
			continue
		}
		generated = append(generated, installed+"/"+name)
		c.rules = append(c.rules, fmt.Sprintf(`genrule(
    name = "installed_header_%d",
    srcs = ["%s"],
    outs = ["%s"],
    cmd = "cp $< $@",
    visibility = ["//visibility:public"],
)
`, len(generated), c.artifact.generated[name], installed+"/"+name))
	}
	c.rules = append(c.rules, fmt.Sprintf(`installed_headers(
    name = "installed_headers",
    hdrs = glob(["%s/**"], allow_empty = True) + %s,
    includes = %s,
    root = "%s",
    visibility = ["//visibility:public"],
)
`, installed, list(generated), list(includes), installed))
	return nil
}

func (c *conversion) addInstalledLibraries() error {
	known := map[string]bool{}
	for _, e := range c.exports {
		for _, name := range libraryNames(e) {
			known[name] = true
		}
	}
	all := c.artifact.libraries()
	libraries := map[string]string{}
	// The linker prefers shared libraries.
	for _, shared := range []bool{true, false} {
		for _, file := range artifact.SortedKeys(all) {
			name := bstbuild.LibraryName(file)
			if strings.Contains(file, ".so") != shared || known[name] || libraries[name] != "" ||
				!strings.HasSuffix(file, ".a") && !strings.HasSuffix(file, ".so") {
				continue
			}
			libraries[name] = all[file]
		}
	}
	for _, name := range artifact.SortedKeys(libraries) {
		needed, err := c.artifact.neededLibraries(libraries[name])
		if err != nil {
			return err
		}
		c.rules = append(c.rules, fmt.Sprintf(`installed_library(
    name = "installed_%s",
    artifact = "%s",
    needed = %s,
    path = "%s",
    visibility = ["//visibility:public"],
)
`, name, c.ArtifactLabel, list(needed), libraries[name]))
		c.exports = append(c.exports, export{
			label:         "@" + c.Repository + "//:" + installedPrefix + name,
			cmakeTarget:   c.Repository + "::" + installedPrefix + name,
			linkLibraries: []string{name},
		})
	}
	return nil
}

// addNames has each library that got installed, however it is provided, under a fixed name.
func (c *conversion) addNames() error {
	labels := map[string]string{}
	for _, e := range c.exports {
		for _, name := range libraryNames(e) {
			if labels[name] == "" {
				labels[name] = strings.ReplaceAll(stringOf(e, label), "@"+c.Repository+"//", "//")
			}
		}
	}
	names := map[string]bool{}
	for file := range c.artifact.libraries() {
		if name := bstbuild.LibraryName(file); labels[name] != "" {
			names[name] = true
		}
	}
	for _, name := range artifact.SortedKeys(names) {
		c.rules = append(c.rules, fmt.Sprintf(`alias(
    name = "library_%s",
    actual = "%s",
    visibility = ["//visibility:public"],
)
`, name, labels[name]))
	}
	c.addSharedNames(names)
	return nil
}

// addSharedNames does the same for shared libraries. That others don't have to know whether
// there is one keeps the conversions of these from depending on that.
func (c *conversion) addSharedNames(names map[string]bool) {
	targets := map[string]string{}
	all := c.artifact.libraries()
	for _, file := range artifact.SortedKeys(all) {
		if target := c.artifact.targets[all[file]]; strings.HasSuffix(target, artifact.SharedSuffix) {
			targets[bstbuild.LibraryName(file)] = target
		}
	}
	for _, name := range artifact.SortedKeys(names) {
		if targets[name] == "" {
			c.rules = append(c.rules, fmt.Sprintf(`no_shared_library(
    name = "shared_%s",
    visibility = ["//visibility:public"],
)
`, name))
			continue
		}
		c.rules = append(c.rules, fmt.Sprintf(`alias(
    name = "shared_%s",
    actual = "%s",
    visibility = ["//visibility:public"],
)
`, name, targets[name]))
	}
}

// addDistributions provides Python packages as they were installed, unless they got converted.
func (c *conversion) addDistributions() error {
	existing, err := os.ReadFile(buildfile.Name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	missing := map[string]string{}
	for _, file := range artifact.SortedKeys(c.artifact.files) {
		if match := patterns.Distribution.FindStringSubmatch(file); match != nil {
			if name := patterns.DistributionTarget(match[2]); !strings.Contains(string(existing), `"`+name+`"`) {
				missing[name] = match[1]
			}
		}
	}
	for _, name := range artifact.SortedKeys(missing) {
		root := installed + "/" + missing[name]
		for file := range c.artifact.files {
			if !strings.HasPrefix(file, missing[name]+"/") || strings.Contains(file, "/__pycache__/") {
				continue
			}
			if err := files.CopyContents(c.artifact.Path+"/files/"+file, installed+"/"+file); err != nil {
				return err
			}
		}
		c.rules = append(c.rules, fmt.Sprintf(`py_library(
    name = "%s",
    srcs = glob(["%[2]s/**/*.py"], allow_empty = True),
    data = glob(["%[2]s/**"], exclude = ["**/*.py"], allow_empty = True),
    imports = ["%[2]s"],
    visibility = ["//visibility:public"],
)
`, name, root))
	}
	return nil
}

// linkableRepeatedly has more than one cc_shared_library() of other elements consist of
// libraries, if there are only static ones. The converter for recordings of builds takes care
// of that itself.
func linkableRepeatedly(text string) string {
	if strings.Contains(text, "\ncc_shared_library(\n") {
		return text
	}
	return staticLibrary.ReplaceAllStringFunc(text, func(rule string) string {
		if strings.Contains(rule, "\n    tags = ") {
			return rule
		}
		return strings.TrimSuffix(rule, ")\n") + "    tags = [\"LINKABLE_MORE_THAN_ONCE\"],\n)\n"
	})
}

func (c *conversion) finishBuildFile() error {
	if err := c.setAllAside(); err != nil {
		return err
	}
	c.addNotInstalled()
	text := ""
	if artifact.Exists(buildfile.Name) {
		lines, err := buildfile.Read(buildfile.Name)
		if err != nil {
			return err
		}
		for _, line := range lines {
			// These only make sense in the main repository.
			if !strings.HasPrefix(line, "# gazelle:cc_search ") {
				text += line
			}
		}
	}
	loads := "load(\"@bonanza_rules//:installed.bzl\", \"assembled_artifact\", \"installed_headers\", \"installed_library\", \"no_shared_library\")\n"
	if !strings.Contains(text, `"py_library"`) && slices.ContainsFunc(c.rules, func(rule string) bool { return strings.HasPrefix(rule, "py_library(") }) {
		loads += "load(\"@rules_python//python:defs.bzl\", \"py_library\")\n"
	}
	srcs := ""
	for _, name := range c.defaultTargets() {
		srcs += "        \"" + name + "\",\n"
	}
	c.rules = append(c.rules, `filegroup(
    name = "all_converted_targets",
    srcs = [
        "`+reportFile+`",
`+srcs+`    ],
    visibility = ["//visibility:public"],
)
`)
	if err := write(buildfile.Name, loads+text+"\n"+strings.Join(c.rules, "\n")); err != nil {
		return err
	}
	directories, err := buildfile.Directories(".")
	if err != nil {
		return err
	}
	for _, directory := range directories {
		if err := errors.Join(c.useStage(path.Join(directory, buildfile.Name)), buildfile.Compact(directory)); err != nil {
			return err
		}
	}
	return nil
}

var staticLibrary = regexp.MustCompile(`(?ms)^cc_library\(\n.*?^\)\n`)

var stagedRule = regexp.MustCompile(`(?m)^((?:cc_(?:binary|library|shared_library|test)|assembled_artifact|command_test|rust_\w+|cargo_build_script)\(\n    name = .*\n)`)

// useStage has Bazel pick the toolchain of the compiler that builds this element.
func (c *conversion) useStage(name string) error {
	if c.Stage == "" {
		return nil
	}
	data, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	return os.WriteFile(name, stagedRule.ReplaceAll([]byte(linkableRepeatedly(string(data))), []byte(
		"${1}    exec_compatible_with = [\"@bonanza_freedesktop_sdk//stages:"+c.Stage+"\"],\n")), 0o644)
}
