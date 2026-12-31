package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/sstriker/buildstream-bazel/internal/recognize"
)

// generatedMarker starts what a stand-in for a tool writes, which is followed by
// the sources that the actual one needs. Compiling that fails, for as far as this
// program doesn't notice it before.
const generatedMarker = "compiler-stand-in needs the contents of"

// actualSuffix is what the names of the actual tools have. These are in the same
// directory as the link to this program that took the place of them.
const actualSuffix = ".actual"

// standsIn is what this program stores about a tool that it took the place of.
type standsIn struct {
	Process   int      `json:"pid"`
	Arguments []string `json:"argv"`
	// Inputs are the sources that lack their contents, relative to the root.
	Inputs []string `json:"inputs"`
}

// tool takes the place of a program that generates files, if a recognizer can
// tell what it would write.
//
// That's only for when it matters: if all inputs are as they are in the project,
// the result of a conversion depends on them already, so it can just as well have
// the actual output.
func (s *standIn) tool(args []string) error {
	path, err := exec.LookPath(os.Args[0])
	if err != nil {
		return err
	}
	runActual := func() error {
		return syscall.Exec(path+actualSuffix, append([]string{os.Args[0]}, args...), os.Environ())
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	if len(s.narrowedSources()) == 0 || !s.isBuildStep(cwd, args) {
		return runActual()
	}
	w, err := recognize.StandIn(recognize.Invocation{Driver: s.program, Args: args, Contents: func(path string) (string, error) {
		body, err := s.readCode(absolute(cwd, path))
		return string(body), err
	}})
	if err != nil {
		return err
	}
	if w == nil {
		return runActual()
	}
	record := standsIn{Process: os.Getpid(), Arguments: append([]string{os.Args[0]}, args...), Inputs: []string{}}
	var lines []string
	lacksContents := len(w.Inputs) == 0
	for _, input := range w.Inputs {
		path := absolute(cwd, input)
		body, err := s.readCode(path)
		if err != nil {
			return err
		}
		if s.isNarrowed(path) {
			record.Inputs = append(record.Inputs, strings.TrimPrefix(path, s.root+"/"))
		}
		lacksContents = lacksContents || s.isNarrowed(path) || strings.Contains(string(body), generatedMarker)
		for _, i := range includedNames(body) {
			if i.computed {
				continue
			}
			if i.quoted {
				lines = append(lines, fmt.Sprintf("#include %q", i.name))
			} else {
				lines = append(lines, "#include <"+i.name+">")
			}
		}
	}
	if !lacksContents {
		return runActual()
	}
	for _, name := range w.Includes {
		lines = append(lines, fmt.Sprintf("#include %q", name))
	}
	// That each output is different makes it possible to tell which one got installed.
	body := func(name string) string {
		origin := strings.ReplaceAll(strings.Join(append(slices.Clone(record.Arguments), name), " "), "*/", "* /")
		return fmt.Sprintf("#error %s %s\n/* %s */\n%s\n", generatedMarker, strings.Join(record.Inputs, " "),
			strings.ReplaceAll(origin, "\n", " "), strings.Join(lines, "\n"))
	}
	for _, name := range w.Files {
		if err := os.WriteFile(name, []byte(body(name)), 0o666); err != nil {
			return err
		}
	}
	if w.Stdout {
		if _, err := os.Stdout.WriteString(body("")); err != nil {
			return err
		}
	}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return appendLines(s.state("stand_ins"), string(data))
}

// isBuildStep returns whether a build tool causes this program to run, other than
// to find out what the system supports.
func (s *standIn) isBuildStep(cwd string, args []string) bool {
	if slices.ContainsFunc(append(args, cwd), func(a string) bool { return strings.HasPrefix(filepath.Base(a), "conftest") }) {
		return false
	}
	tool, _ := buildTool(ancestors())
	return tool
}

// needGenerated reports the sources that are needed because a compiler told that
// it got what a stand-in for a tool wrote. If that is one that doesn't have any, an
// asterisk stands for all sources, as there are no stand-ins with these.
func (s *standIn) needGenerated(messages []byte) error {
	for line := range strings.Lines(string(messages)) {
		_, names, ok := strings.Cut(line, "#error "+generatedMarker)
		if !ok {
			continue
		}
		needed := strings.Fields(names)
		if len(needed) == 0 {
			needed = []string{"*"}
		}
		if err := appendLines(s.state("needed_sources"), needed...); err != nil {
			return err
		}
	}
	return nil
}
