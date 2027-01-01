package main

import (
	"os"
	"path"
	"regexp"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/buildfile"
)

var (
	programRule = regexp.MustCompile(`(?ms)^(?:cc|rust|command)_(binary|test)\(\n    name = "([^"]+)",\n.*?^\)\n`)
	tagsList    = regexp.MustCompile(`(?m)^    tags = \[`)
)

// installs returns whether an element installs what a target builds. If it isn't known
// where a program comes from, those of which the name is the same may be it.
func (c *conversion) installs(label string) bool {
	for _, target := range c.artifact.targets {
		if target == label {
			return true
		}
	}
	name := label[strings.LastIndex(label, ":")+1:]
	for file := range c.artifact.placeholders {
		if c.artifact.targets[file] == "" && path.Base(file) == path.Base(name) {
			return true
		}
	}
	return false
}

// setAside keeps programs out of a default build that an element builds, but doesn't
// install. Mostly these are for its tests. They still get built for rules that run them, and
// by name. It returns the text of a BUILD file with those marked as manual.
func (c *conversion) setAside(directory, text string) string {
	known := len(c.artifact.targets) > 0
	return programRule.ReplaceAllStringFunc(text, func(rule string) string {
		match := programRule.FindStringSubmatch(rule)
		label := "//" + strings.TrimPrefix(directory, ".") + ":" + match[2]
		if match[1] == "test" {
			// Only a request to run tests should build these.
			c.notInstalled[label] = true
			return rule
		}
		if !c.notInstalled[label] && (!known || c.installs(label)) {
			return rule
		}
		c.notInstalled[label] = true
		if tagsList.MatchString(rule) {
			return tagsList.ReplaceAllString(rule, `    tags = ["manual", `)
		}
		return strings.TrimSuffix(rule, ")\n") + "    tags = [\"manual\"],\n)\n"
	})
}

// defaultTargets returns labels of what to build by default.
func (c *conversion) defaultTargets() []string {
	var labels []string
	for _, name := range c.converted {
		label := name
		if !strings.Contains(name, "//") {
			label = "//:" + strings.TrimPrefix(name, ":")
		}
		if !c.notInstalled[label] {
			if local, ok := strings.CutPrefix(label, "//:"); ok {
				label = ":" + local
			}
			labels = append(labels, label)
		}
	}
	return labels
}

// setAllAside does so for all BUILD files.
func (c *conversion) setAllAside() error {
	directories, err := buildfile.Directories(".")
	if err != nil {
		return err
	}
	for _, directory := range directories {
		name := path.Join(directory, buildfile.Name)
		data, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		if text := c.setAside(directory, string(data)); text != string(data) {
			if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
				return err
			}
		}
	}
	return nil
}

// addNotInstalled adds a target to build the others at once.
func (c *conversion) addNotInstalled() {
	labels := artifact.SortedKeys(c.notInstalled)
	c.report["not_installed"] = append([]string{}, labels...)
	if len(labels) == 0 {
		return
	}
	c.rules = append(c.rules, `filegroup(
    name = "not_installed",
    testonly = True,
    srcs = `+list(labels)+`,
    tags = ["manual"],
    visibility = ["//visibility:public"],
)
`)
}
