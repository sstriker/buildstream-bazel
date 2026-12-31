package main

import (
	"fmt"
	"maps"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
)

// input is a file that a program would read.
type input struct {
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`
	// Placeholder is the original path if integration-stand-in wrote it.
	Placeholder string `json:"placeholder"`
	// Copy is the name of one, for files that aren't from an element.
	Copy string `json:"copy"`
}

// invocation is what integration-stand-in writes for each program that it takes the place of.
type invocation struct {
	Tool        string   `json:"tool"`
	Arguments   []string `json:"argv"`
	Directory   string   `json:"cwd"`
	Files       []string `json:"files"`
	Directories []string `json:"directories"`
	Reads       []string `json:"reads"`
	Loads       []string `json:"loads"`
	Environment []string `json:"environment"`
	Inputs      struct {
		Directories map[string]bool   `json:"directories"`
		Files       map[string]input  `json:"files"`
		Links       map[string]string `json:"links"`
	} `json:"inputs"`
}

func (i *invocation) outputs() []string {
	return slices.Concat(i.Files, i.Directories)
}

// written returns the original path of a placeholder, or nothing if it is another file.
func written(full string) (string, error) {
	if bstbuild.IntegrationPlaceholder(full) == "" {
		return "", nil
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return "", err
	}
	lines := strings.Split(string(data), "\n")
	if len(lines) < 2 {
		return "", fmt.Errorf("%s doesn't tell what it is", full)
	}
	return lines[1], nil
}

// addIndexes describes the actions. This is before files get moved to the image.
func (c *conversion) addIndexes() error {
	invocations, err := bstbuild.ReadLines[invocation](c.directory + "/integration")
	if err != nil {
		return err
	}
	for number, group := range groups(invocations) {
		var members []*invocation
		for _, i := range group {
			members = append(members, &invocations[i])
			for _, name := range invocations[i].outputs() {
				c.byOutput[name] = number
			}
		}
		description, err := c.describeIndex(members)
		if err != nil {
			return err
		}
		c.indexes = append(c.indexes, description)
	}
	return nil
}

// groups returns lists of numbers of those that have to run together, in order.
func groups(invocations []invocation) [][]int {
	var result []*[]int
	writes := map[string]*[]int{}
	for number := range invocations {
		i := &invocations[number]
		uses := i.outputs()
		for _, file := range i.Inputs.Files {
			uses = append(uses, file.Placeholder)
		}
		group := []int{number}
		for _, name := range uses {
			earlier := writes[name]
			if index := slices.Index(result, earlier); earlier != nil && index >= 0 {
				result = slices.Delete(result, index, index+1)
				group = append(group, *earlier...)
			}
		}
		slices.Sort(group)
		result = append(result, &group)
		for _, member := range group {
			for _, name := range invocations[member].outputs() {
				writes[name] = &group
			}
		}
	}
	lists := make([][]int, 0, len(result))
	for _, group := range result {
		lists = append(lists, *group)
	}
	return lists
}

func globs(expressions []string) (*regexp.Regexp, error) {
	if len(expressions) == 0 {
		// This doesn't match anything.
		return regexp.Compile(`[^\x00-\x{10FFFF}]`)
	}
	alternatives := make([]string, 0, len(expressions))
	for _, glob := range expressions {
		alternatives = append(alternatives, artifact.GlobToRegexp(glob))
	}
	return regexp.Compile(`\A(?:` + strings.Join(alternatives, "|") + `)\z`)
}

func sorted(set map[string]bool) []string {
	return artifact.SortedKeys(set)
}

// describeIndex returns an entry of indexes.json.
func (c *conversion) describeIndex(invocations []*invocation) (map[string]any, error) {
	commands := []any{}
	outputs, reads, loads, directories := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	files, links := map[string]map[string]string{}, map[string]string{}
	var programs []string
	for _, i := range invocations {
		for set, names := range map[*map[string]bool][]string{&outputs: i.outputs(), &reads: i.Reads, &loads: i.Loads} {
			for _, name := range names {
				(*set)[name] = true
			}
		}
		environment := map[string]string{}
		for _, variable := range i.Environment {
			name, value, _ := strings.Cut(variable, "=")
			environment[name] = value
		}
		// This is what made the dynamic loader tell what it does.
		delete(environment, "LD_DEBUG")
		delete(environment, "LD_DEBUG_OUTPUT")
		commands = append(commands, map[string]any{"argv": i.Arguments, "cwd": i.Directory, "environment": environment})
		for _, directory := range bstbuild.ToolDirectories {
			programs = append(programs, directory+"/"+i.Tool)
		}
		maps.Copy(directories, i.Inputs.Directories)
		described, err := c.describeInputs(i)
		if err != nil {
			return nil, err
		}
		if !merge(files, described) || !merge(links, i.Inputs.Links) {
			return nil, unsupported("Commands change what " + i.Tool + " reads")
		}
	}
	isLoaded, err := globs(sorted(loads))
	if err != nil {
		return nil, err
	}
	for name, file := range files {
		if file["element"] != "" && isLoaded.MatchString(name) {
			programs = append(programs, name)
		}
	}
	elements, err := c.elementsFor(programs)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"commands": commands, "directories": sorted(directories), "elements": sorted(elements), "files": files,
		"links": links, "outputs": sorted(outputs), "reads": sorted(reads),
	}, nil
}

// merge adds values to a map, and returns whether none of these differ from what it has.
func merge[V any](to, from map[string]V) bool {
	for name, value := range from {
		if previous, ok := to[name]; ok && !reflect.DeepEqual(previous, value) {
			return false
		}
		to[name] = value
	}
	return true
}

// describeInputs returns what files of indexes.json has. It lacks those of earlier commands.
func (c *conversion) describeInputs(i *invocation) (map[string]map[string]string, error) {
	result := map[string]map[string]string{}
	for _, name := range artifact.SortedKeys(i.Inputs.Files) {
		file := i.Inputs.Files[name]
		source := ""
		o, ok := c.origins[bstbuild.Identity{Device: file.Device, Inode: file.Inode}]
		switch {
		case ok:
			actual, err := c.isActual(o.element, o.path)
			if err != nil {
				return nil, err
			}
			if !actual {
				result[name] = map[string]string{"element": o.element, "path": o.path}
				continue
			}
			source = c.Artifacts[o.element].Path + "/files/" + o.path
			if info, err := os.Stat(source); err != nil {
				return nil, err
			} else if info.Size() != o.size {
				return nil, unsupported("Commands change " + name)
			}
		case file.Placeholder != "":
			continue
		case file.Copy != "":
			source = c.directory + "/inputs/" + file.Copy
		default:
			return nil, unsupported("There is no telling what " + name + " is")
		}
		stored, err := c.store("inputs", source)
		if err != nil {
			return nil, err
		}
		result[name] = map[string]string{"input": stored}
	}
	return result, nil
}
