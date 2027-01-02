// Command update-descriptions stores the BUILD files of converted elements, like a lock file.
//
//	update-descriptions [-command <command>]... <directory> [<element>...]
//
// It builds the described_element() of each, and of all elements that these depend on, and
// copies the results to the directory. If that is the one of the attribute descriptions of
// bst.project(), the next build has targets for what these elements consist of, without having
// to build other elements as a whole to convert them. The default is to update the ones that
// are in the directory already.
//
// An edit of code needs no update. One of a makefile, of which headers a source includes, or of
// what configures an element can change what its targets are.
//
// The command is what to run Bazel with, such as bazel, one argument at a time. It gets run in
// the current directory. Results of actions have to be there as files afterwards, so this
// can't use Bonanza yet.
//
// The directory has a subdirectory for each element, such as components/libpng, and the names
// of all of these in index.json.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

const repository = "@described_sdk"

// bazel runs commands, the output of which consists of lines.
type bazel []string

func (b bazel) run(command string, arguments ...string) ([]string, error) {
	c := exec.Command(b[0], slices.Concat(b[1:], []string{command}, arguments)...)
	var output, messages bytes.Buffer
	c.Stdout, c.Stderr = &output, &messages
	if err := c.Run(); err != nil {
		text := messages.Bytes()
		return nil, fmt.Errorf("%s\n%s %s: %w", text[max(0, len(text)-4000):], b[0], command, err)
	}
	return strings.Fields(output.String()), nil
}

func directoryOf(element string) string {
	return strings.ReplaceAll(strings.TrimSuffix(element, ".bst"), ":", "/")
}

func label(element string) string {
	directory := directoryOf(element)
	return repository + "//" + directory + ":" + path.Base(directory)
}

// described returns the packages of elements, and of those that they depend on.
func (b bazel) described(elements []string) ([]string, error) {
	var labels []string
	for _, element := range elements {
		labels = append(labels, label(element))
	}
	found, err := b.run("query", fmt.Sprintf(`kind("described_element rule", deps(set(%s)))`, strings.Join(labels, " ")))
	if err != nil {
		return nil, err
	}
	var result []string
	for _, name := range found {
		_, name, _ = strings.Cut(name, "//")
		name, _, _ = strings.Cut(name, ":")
		result = append(result, name)
	}
	slices.Sort(result)
	return slices.Compact(result), nil
}

// outputs builds elements and returns the directories with the results, by package.
func (b bazel) outputs(packages []string) (map[string]string, error) {
	var labels []string
	for _, name := range packages {
		labels = append(labels, label(name))
	}
	if _, err := b.run("build", labels...); err != nil {
		return nil, err
	}
	found, err := b.run("cquery", "--output=files", "set("+strings.Join(labels, " ")+")")
	if err != nil {
		return nil, err
	}
	root, err := b.run("info", "execution_root")
	if err != nil {
		return nil, err
	}
	result := map[string]string{}
	for _, name := range packages {
		suffix := "/" + name + "/" + path.Base(name) + "/description"
		i := slices.IndexFunc(found, func(file string) bool { return strings.HasSuffix(file, suffix) })
		if i < 0 {
			return nil, fmt.Errorf("%s has no output", label(name))
		}
		result[name] = filepath.Join(strings.Join(root, " "), found[i])
	}
	return result, nil
}

// store replaces the description of an element, and returns what became of it.
func store(from, to string) (string, error) {
	status := "changed"
	if !artifact.Exists(to) {
		status = "added"
	}
	different, err := files.Different(from, to)
	if err != nil {
		return "", err
	}
	if len(different) == 0 {
		return "same", nil
	}
	return status, errors.Join(os.RemoveAll(to), files.CopyTree(from, to))
}

func run(b bazel, directory string, elements []string) error {
	var known struct {
		Elements []string `json:"elements"`
	}
	file := directory + "/index.json"
	if artifact.Exists(file) {
		if err := pyjson.ReadFile(file, &known); err != nil {
			return err
		}
	}
	if len(elements) == 0 {
		elements = known.Elements
	}
	if len(elements) == 0 {
		return errors.New("there are no elements to update yet, so specify some")
	}
	packages, err := b.described(elements)
	if err != nil {
		return err
	}
	outputs, err := b.outputs(packages)
	if err != nil {
		return err
	}
	for _, name := range packages {
		status, err := store(outputs[name], directory+"/"+name)
		if err != nil {
			return err
		}
		fmt.Println(status, name)
	}
	all := slices.Concat(known.Elements, packages)
	slices.Sort(all)
	return pyjson.WriteFile(file, map[string]any{"elements": slices.Compact(all)})
}

func main() {
	var command bazel
	flag.Func("command", "a part of the command to run Bazel with (repeatable, default bazel)", func(value string) error {
		command = append(command, value)
		return nil
	})
	flag.Parse()
	if flag.NArg() < 1 {
		fmt.Fprintf(os.Stderr, "usage: %s [-command <command>]... <directory> [<element>...]\n", os.Args[0])
		os.Exit(2)
	}
	if len(command) == 0 {
		command = bazel{"bazel"}
	}
	if err := run(command, flag.Arg(0), flag.Args()[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
