package main

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/buildfile"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// umbrella is a target that models find_package() of a project whose include directory
// exposes the headers of all of its targets.
type umbrella struct {
	label string
	// public has the labels of targets that the project exposes to others.
	public map[string]bool
}

// writeUmbrellas declares these targets, by the repository of the projects.
func (c *conversion) writeUmbrellas() error {
	c.umbrellas = map[string]umbrella{}
	if c.manifest == "" {
		return nil
	}
	var manifest struct {
		Elements []struct {
			Label string   `json:"umbrella_label"`
			Deps  []string `json:"umbrella_deps"`
		} `json:"elements"`
	}
	if err := pyjson.ReadFile(c.manifest, &manifest); err != nil {
		return err
	}
	for _, element := range manifest.Elements {
		label, ok := strings.CutPrefix(element.Label, "//")
		if !ok {
			continue
		}
		directory, name, _ := strings.Cut(label, ":")
		if err := os.MkdirAll(directory, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(directory+"/"+buildfile.Name, []byte(fmt.Sprintf(`load("@bonanza_rules//:repository_includes.bzl", "repository_includes")
load("@rules_cc//cc:defs.bzl", "cc_library")

repository_includes(
    name = %[2]s,
    deps = %[3]s,
)

cc_library(
    name = %[1]s,
    visibility = ["//visibility:public"],
    deps = [%[4]s] + %[3]s,
)
`, buildfile.Quote(name), buildfile.Quote(name+"_includes"), buildfile.QuoteList(element.Deps), buildfile.Quote(":"+name+"_includes"))), 0o644); err != nil {
			return err
		}
		for _, dep := range element.Deps {
			repository, _, _ := strings.Cut(dep, "//")
			if c.umbrellas[repository].label == "" {
				c.umbrellas[repository] = umbrella{element.Label, map[string]bool{}}
			}
			c.umbrellas[repository].public[dep] = true
		}
	}
	return nil
}

func (c *conversion) adjust(lines buildfile.Lines) (buildfile.Lines, error) {
	for i, line := range lines {
		if strings.HasPrefix(line, "    cmd = ") {
			// Bonanza lacks the former, and this is not the main repository.
			lines[i] = strings.ReplaceAll(c.useExternalRoot(line), "$(GENDIR)", "$(BINDIR)/"+strings.TrimRight(c.ExternalRoot, "/"))
		}
	}
	c.adjustResponseFiles(lines)
	for _, step := range []func(buildfile.Lines) error{useCMake, useCompiler, useProtobuf, c.addCommandSrcs, c.usePrefixes, buildfile.Lines.UseRootfs, c.replaceLabels, c.preferHeaders} {
		if err := step(lines); err != nil {
			return nil, err
		}
	}
	if len(c.umbrellas) > 0 {
		return c.useUmbrellas(lines), nil
	}
	return lines, nil
}

// useExternalRoot is for commands of genrules, which refer to some sources by their path in
// the main repository. This one is external.
func (c *conversion) useExternalRoot(line string) string {
	return insert(line, c.project, c.ExternalRoot, func(before, after string) bool {
		if after != "" && after[0] != '/' && isWord(after[0]) {
			return false
		}
		return before == "" || strings.HasSuffix(before, "-I") || strings.HasSuffix(before, "$$root/") ||
			!isWord(before[len(before)-1]) && !strings.ContainsRune("/.:@+-", rune(before[len(before)-1]))
	})
}

func isWord(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= 0x80
}

// insert adds a prefix to each occurrence of a text, depending on what surrounds it.
func insert(line, text, prefix string, selected func(before, after string) bool) string {
	var result strings.Builder
	position := 0
	for {
		i := strings.Index(line[position:], text)
		if i < 0 {
			result.WriteString(line[position:])
			return result.String()
		}
		begin, end := position+i, position+i+len(text)
		result.WriteString(line[position:begin])
		if selected(line[:begin], line[end:]) {
			result.WriteString(prefix)
		}
		result.WriteString(text)
		position = end
	}
}

var responseFile = regexp.MustCompile(`\A    out = ".*\.(args|data)",\n?\z`)

// adjustResponseFiles does the same for files that commands get arguments from, like the ones of VTK.
func (c *conversion) adjustResponseFiles(lines buildfile.Lines) {
	_ = lines.Rules(func(begin, end int) error {
		if lines[begin] != "write_file(\n" || !slices.ContainsFunc(lines[begin:end], responseFile.MatchString) {
			return nil
		}
		for i := begin; i < end; i++ {
			if strings.HasPrefix(lines[i], "        ") {
				lines[i] = c.useExternalRoot(lines[i])
			}
		}
		return nil
	})
}

// commands calls a function for each command of a genrule, with the lines of that.
func commands(lines buildfile.Lines, visit func(line, begin, end int)) error {
	return lines.Rules(func(begin, end int) error {
		for i := begin; i < end && lines[begin] == "genrule(\n"; i++ {
			if strings.HasPrefix(lines[i], "    cmd = ") {
				visit(i, begin, end)
			}
		}
		return nil
	})
}

// workspace returns what relative paths need to begin with. Commands that change the
// directory keep the original one in $root.
func workspace(command string) string {
	if strings.Contains(command, `root=\"$$PWD\"`) {
		return "$$root/"
	}
	return ""
}

// useCMake replaces the path of the CMake that the project got converted with.
func useCMake(lines buildfile.Lines) error {
	program, err := exec.LookPath("cmake")
	if err != nil {
		return err
	}
	cmake := regexp.MustCompile(regexp.QuoteMeta(program) + `([ "\\])`)
	return commands(lines, func(line, begin, end int) {
		if !cmake.MatchString(lines[line]) {
			return
		}
		root := workspace(lines[line])
		lines[line] = cmake.ReplaceAllStringFunc(lines[line], func(match string) string {
			return root + "$(execpath @converter_tools//:cmake/bin/cmake)" + match[len(match)-1:]
		})
		lines.AddTo(begin, end, "tools", "@converter_tools//:cmake/bin/cmake")
		lines.AddTo(begin, end, "srcs", "@converter_tools//:cmake_modules")
	})
}

var compilerVariable = regexp.MustCompile(`\$\((AR|CC|NM)\)`)

// useCompiler has commands that run the compiler depend on its files. Bazel does that for
// them, but Bonanza only replaces the variable.
func useCompiler(lines buildfile.Lines) error {
	return commands(lines, func(line, begin, end int) {
		if compilerVariable.MatchString(lines[line]) {
			lines.AddTo(begin, end, "srcs", "@bazel_tools//tools/cpp:current_cc_toolchain")
		}
	})
}

var (
	protoDirectory  = regexp.MustCompile(`-I (/[^ $\\"]+) `)
	wellKnownProtos = []string{
		"any", "api", "descriptor", "duration", "empty", "field_mask", "source_context", "struct",
		"timestamp", "type", "wrappers",
	}
)

// useProtobuf has protoc import the .proto files of @protobuf, and not those of an installed one.
func useProtobuf(lines buildfile.Lines) error {
	var labels []string
	for _, name := range wellKnownProtos {
		labels = append(labels, "@protobuf//src/google/protobuf:"+name+".proto")
	}
	return commands(lines, func(line, begin, end int) {
		for _, match := range protoDirectory.FindAllStringSubmatch(lines[line], -1) {
			if !artifact.IsFile(match[1] + "/google/protobuf/any.proto") {
				continue
			}
			lines[line] = strings.ReplaceAll(
				lines[line], "-I "+match[1]+" ", "-I $$(p=$(execpath "+labels[0]+"); echo $${p%/google/protobuf/*}) ")
			lines.AddTo(begin, end, "srcs", labels...)
		}
	})
}

// usePrefixes gives commands the files of other projects that they use, like scripts. These
// are only at the path that the project got configured with while that happens.
func (c *conversion) usePrefixes(lines buildfile.Lines) error {
	for _, directory := range artifact.SortedKeys(c.Prefixes) {
		repository, _, _ := strings.Cut(c.Prefixes[directory], "//")
		installed := regexp.MustCompile(`([ "'=])` + regexp.QuoteMeta(directory) + "/")
		if err := commands(lines, func(line, begin, end int) {
			if !installed.MatchString(lines[line]) {
				return
			}
			lines[line] = installed.ReplaceAllString(lines[line], "${1}"+
				strings.ReplaceAll(workspace(lines[line]), "$", "$$")+
				"external/"+strings.TrimLeft(repository, "@")+"/prefix/")
			lines.AddTo(begin, end, "srcs", repository+"//:prefix")
		}); err != nil {
			return err
		}
	}
	return nil
}

// preferHeaders finds headers in some directories before those of other projects.
func (c *conversion) preferHeaders(lines buildfile.Lines) error {
	var copts []string
	for _, directory := range c.QuoteIncludes {
		copts = append(copts, "-iquote", c.ExternalRoot+c.project+"/"+directory)
	}
	if len(copts) == 0 {
		return nil
	}
	return lines.Rules(func(begin, end int) error {
		switch lines[begin] {
		case "cc_binary(\n", "cc_library(\n", "cc_test(\n":
			lines.AddTo(begin, end, "copts", copts...)
		}
		return nil
	})
}

// replaceLabels uses other targets than those of the imports manifest.
func (c *conversion) replaceLabels(lines buildfile.Lines) error {
	for _, old := range artifact.SortedKeys(c.ReplaceLabels) {
		// It is for all targets in a package if it ends with a colon.
		expression := regexp.QuoteMeta(old) + `($|[^\w/.:+-])`
		if strings.HasSuffix(old, ":") {
			expression = regexp.QuoteMeta(old) + `()`
		}
		label := regexp.MustCompile(expression)
		replacement := strings.ReplaceAll(c.ReplaceLabels[old], "$", "$$") + "${1}"
		for i := range lines {
			lines[i] = label.ReplaceAllString(lines[i], replacement)
		}
	}
	return nil
}

var listedDependency = regexp.MustCompile(`\A +"((@[^/"]+)//[^"]+)",\n\z`)

// useUmbrellas replaces libraries that are private to their project by its umbrella.
//
// CMake lists all libraries that end up on the command line of the linker, including ones
// that the project does not expose to others.
func (c *conversion) useUmbrellas(lines buildfile.Lines) buildfile.Lines {
	var result buildfile.Lines
	listed := map[string]bool{}
	for _, line := range lines {
		if !strings.HasPrefix(line, "        ") {
			clear(listed)
		}
		dep := listedDependency.FindStringSubmatch(line)
		if dep != nil {
			if u, ok := c.umbrellas[dep[2]]; ok && !u.public[dep[1]] {
				line = strings.ReplaceAll(line, dep[1], u.label)
			}
		}
		entry := strings.TrimSpace(line)
		if strings.HasPrefix(entry, `"//`) || dep != nil {
			if listed[entry] {
				continue
			}
			listed[entry] = true
		}
		result = append(result, line)
	}
	return result
}
