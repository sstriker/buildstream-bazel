package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/buildfile"
)

var (
	outputList = regexp.MustCompile(`(?ms)^    outs = \[(.*?)\]`)
	quotedName = regexp.MustCompile(`"([^"]+)"`)
)

// outputs returns the names of files that rules write.
func outputs() (map[string]bool, error) {
	data, err := os.ReadFile(buildfile.Name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	result := map[string]bool{}
	for _, match := range outputList.FindAllSubmatch(data, -1) {
		for _, name := range quotedName.FindAllSubmatch(match[1], -1) {
			result[string(name[1])] = true
		}
	}
	return result, nil
}

// addArtifact provides all that the element installs. If the targets of the conversion build
// everything in there that needs to be built, it consists of what these do. If not, it is
// the output of a whole build.
func (c *conversion) addArtifact() error {
	generated, err := outputs()
	if err != nil {
		return err
	}
	missing, paths := []string{}, map[string][]string{}
	var sources []string
	for _, name := range artifact.SortedKeys(c.artifact.placeholders) {
		if debugSource.MatchString(name) {
			continue
		}
		label := c.artifact.targets[name]
		if label == "" {
			label = c.artifact.generated[name]
		}
		if label == "" {
			missing = append(missing, name)
			continue
		}
		if source, local := strings.CutPrefix(label, "//:"); local && c.artifact.placeholders[name] == "file" && !generated[source] {
			sources = append(sources, source)
		}
		paths[label] = append(paths[label], name)
	}
	if c.InterfaceLabel == "" || c.artifact.placeholders == nil || len(missing) > 0 {
		c.report["not_built_by_targets"] = missing
		c.rules = append(c.rules, fmt.Sprintf(`alias(
    name = "artifact",
    actual = "%s",
    visibility = ["//visibility:public"],
)
`, c.ArtifactLabel))
		return nil
	}
	if len(sources) > 0 {
		c.rules = append(c.rules, "exports_files("+list(sources)+")\n")
	}
	var files strings.Builder
	for _, label := range artifact.SortedKeys(paths) {
		fmt.Fprintf(&files, "        %s: %s,\n", quote(label), quote(strings.Join(paths[label], "\n")))
	}
	c.rules = append(c.rules, fmt.Sprintf(`assembled_artifact(
    name = "artifact",
    built = {
%s    },
    interface = "%s",
    program = "%s",
    visibility = ["//visibility:public"],
)
`, files.String(), c.InterfaceLabel, c.AssemblingProgram))
	return nil
}
