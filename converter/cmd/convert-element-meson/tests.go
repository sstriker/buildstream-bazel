package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sstriker/buildstream-bazel/converter/internal/testrules"
	"github.com/sstriker/buildstream-bazel/converter/ir"
)

const unsupportedMesonTest = "unsupported-meson-test"

// defaultTestTimeout is what Meson has if a project doesn't say, in seconds.
const defaultTestTimeout = 30

// reservedTags have a meaning for Bazel, so names of suites can't be those.
var reservedTags = []string{"exclusive", "external", "local", "manual", "no-cache", "no-remote", "no-sandbox"}

// addTests has programs that Meson runs as tests become ones for Bazel too.
func (l *lowerer) addTests(pkg *ir.Package, targets []namedTarget, report *Report) {
	paths := testrules.Paths{Source: l.opts.SourceRoot, Build: l.opts.BuildDir, Outputs: map[string]string{}}
	programs, labels := map[string]string{}, map[string][]string{}
	kinds := map[string]ir.Kind{}
	for _, t := range pkg.Targets {
		kinds[t.Name] = t.Kind
	}
	keep := map[string]bool{}
	anyInstalled := false
	for _, t := range targets {
		anyInstalled = anyInstalled || t.Installed
		kind, exists := kinds[t.Name]
		outputs, err := relativizeOutputs(t.Filename, l.opts.BuildDir)
		if !exists || err != nil {
			continue
		}
		switch {
		case kind == ir.KindCCBinary:
			for _, output := range outputs {
				paths.Outputs[output], programs[output] = ":"+t.Name, t.Name
			}
			labels[t.ID] = []string{":" + t.Name}
			keep[t.Name] = t.Installed
		case t.Type == "custom":
			for _, output := range outputs {
				paths.Outputs[output] = output
			}
			labels[t.ID] = outputs
		}
	}
	var tests []testrules.Test
	for _, t := range l.intro.Tests {
		program := ""
		if len(t.Cmd) > 0 {
			if rel, err := filepath.Rel(l.opts.BuildDir, t.Cmd[0]); err == nil {
				program = programs[filepath.ToSlash(rel)]
			}
		}
		if reason := t.unsupported(program, l.opts.BuildDir); reason != "" {
			report.Tests = append(report.Tests, Refusal{Target: t.Name, Code: unsupportedMesonTest, Message: reason})
			continue
		}
		test := testrules.Test{Name: t.Name, Program: program, Args: t.Cmd[1:], Env: t.Env, Tags: t.tags()}
		if t.Timeout <= 0 {
			test.Timeout = 24 * time.Hour // As Bazel's longest one.
		} else if t.Timeout != defaultTestTimeout {
			test.Timeout = time.Duration(t.Timeout) * time.Second
		}
		for _, id := range t.Depends {
			for _, label := range labels[id] {
				if label != ":"+program {
					test.Data = append(test.Data, label)
				}
			}
		}
		tests = append(tests, test)
	}
	testrules.Add(pkg, tests, paths, keep)
	for _, t := range pkg.Targets {
		if installed, known := keep[t.Name]; anyInstalled && t.Kind == ir.KindCCBinary && known && !installed {
			report.NotInstalled = append(report.NotInstalled, t.Name)
		}
	}
}

// unsupported returns why there can't be a rule for a test, if that is so.
func (t Test) unsupported(program, buildDir string) string {
	switch {
	case program == "":
		return "it isn't a program that gets built which runs it"
	case t.shouldFail:
		return "it needs to fail"
	case t.Workdir != "" && filepath.Clean(t.Workdir) != buildDir:
		return "it runs in another directory"
	}
	return ""
}

func (t Test) tags() []string {
	var tags []string
	for _, suite := range t.Suite {
		// The first part is the name of the project.
		if _, name, ok := strings.Cut(suite, ":"); ok && name != "" && !slices.Contains(reservedTags, name) {
			tags = append(tags, name)
		}
	}
	if !t.Parallel {
		tags = append(tags, "exclusive")
	}
	return tags
}

// readExpectedFailures prints whether each test needs to fail. Only a file for Meson itself has
// that. It doesn't use Meson's code, or any other that the file refers to.
const readExpectedFailures = `
import json, pickle, sys


class Any:
    def __new__(cls, *args, **kwargs):
        return object.__new__(cls)

    def __init__(self, *args, **kwargs):
        pass

    def __setstate__(self, state):
        self.__dict__.update(state)


class Unpickler(pickle.Unpickler):
    def find_class(self, module, name):
        return Any


with open(sys.argv[1], "rb") as f:
    json.dump([bool(test.should_fail) for test in Unpickler(f).load()], sys.stdout)
`

// addExpectedFailures sets shouldFail. Without that, such tests would be ones that always fail.
func addExpectedFailures(tests []Test, file string) error {
	if len(tests) == 0 {
		return nil
	}
	if _, err := os.Stat(file); errors.Is(err, fs.ErrNotExist) {
		return nil // With --info-dir, there may just be the documented files.
	}
	cmd := exec.Command("python3", "-I", "-c", readExpectedFailures, file)
	cmd.Stderr = os.Stderr
	output, err := cmd.Output()
	var expected []bool
	if err == nil {
		err = json.Unmarshal(output, &expected)
	}
	if err == nil && len(expected) != len(tests) {
		err = fmt.Errorf("it has %d tests instead of %d", len(expected), len(tests))
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", file, err)
	}
	for i := range tests {
		tests[i].shouldFail = expected[i]
	}
	return nil
}
