package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/testrun"
)

// testRunner is the name to run this by after a build, to find out what its tests run.
const testRunner = "run-tests"

// runTests has the project build and run its tests, by way of the commands that ran Make to
// build it. Those of recorded traces tell. That any of this fails doesn't matter: there just
// is no test then.
func (s *standIn) runTests() error {
	traces, err := filepath.Glob(filepath.Join(s.directory, "recording", "*.trace"))
	if err != nil {
		return err
	}
	slices.Sort(traces)
	var recorded strings.Builder
	for _, name := range traces {
		data, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		recorded.Write(data)
	}
	for _, m := range testrun.Makes(recorded.String()) {
		if info, err := os.Stat(m.Directory); err != nil || !info.IsDir() {
			continue
		}
		for _, target := range []string{"check", "test"} {
			output, err := s.runTestsWith(m, target)
			if err != nil {
				return err
			}
			if strings.Contains(output, fmt.Sprintf("No rule to make target '%s'.", target)) {
				continue
			}
			line, err := json.Marshal(testrun.Command{Directory: m.Directory, Arguments: append(slices.Clone(m.Args), target)})
			if err != nil {
				return err
			}
			if err := appendLines(s.state(testrun.CommandsFile), string(line)); err != nil {
				return err
			}
			break
		}
	}
	return nil
}

func (s *standIn) runTestsWith(m testrun.Make, target string) (string, error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return "", err
	}
	defer reader.Close()
	// Make exports variables that its arguments set.
	baseline := testrun.Baseline{Environment: append(os.Environ(), m.Args[1:]...), Output: identify(writer), Started: time.Now().UnixNano()}
	data, err := json.Marshal(baseline)
	if err == nil {
		err = os.WriteFile(s.state(testrun.BaselineFile), data, 0o644)
	}
	if err != nil {
		writer.Close()
		return "", err
	}
	// Placeholders succeed even if they shouldn't, which must not keep others from running.
	command := exec.Command(m.Args[0], append(slices.Clone(m.Args[1:]), "-i", target)...)
	command.Dir = m.Directory
	command.Env = append(os.Environ(), testrun.Variable+"="+s.state())
	command.Stdout, command.Stderr = writer, writer
	err = command.Start()
	writer.Close()
	if err != nil {
		return "", err
	}
	var output strings.Builder
	_, err = io.Copy(io.MultiWriter(&output, os.Stderr), reader)
	_ = command.Wait()
	return output.String(), err
}

// identify tells which file something is.
func identify(file *os.File) string {
	info, err := file.Stat()
	if err != nil {
		return ""
	}
	status := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d:%d", status.Dev, status.Ino)
}

// generatesCode matches the names of what programs create for the project to compile.
var generatesCode = regexp.MustCompile(`\.(?:c|cc|cpp|cxx|def|h|hh|hpp|inc|map|s|S|sym|tab|ver)$`)

// recordTest writes how a placeholder runs, in case that is a test. It returns false for a
// program that generates code.
func (s *standIn) recordTest(path string) (bool, error) {
	if os.Getenv(testrun.Variable) == "" {
		return false, nil
	}
	var baseline testrun.Baseline
	data, err := os.ReadFile(s.state(testrun.BaselineFile))
	if err == nil {
		err = json.Unmarshal(data, &baseline)
	}
	if err != nil {
		return false, err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return false, err
	}
	output, _ := os.Readlink("/proc/self/fd/1")
	if generatesCode.MatchString(output) {
		return false, nil
	}
	for _, a := range os.Args[1:] {
		if generatesCode.MatchString(a) && !isRegular(absolute(cwd, a)) {
			return false, nil
		}
	}
	r := testrun.Run{Process: os.Getpid(), Program: path, Args: append([]string{}, os.Args[1:]...), Directory: cwd, Environment: changedVariables(baseline.Environment, os.Environ())}
	if info, err := os.Stat(path); err == nil {
		r.OnlyTest = info.ModTime().UnixNano() >= baseline.Started
	}
	if name, ok := strings.CutSuffix(filepath.Base(output), ".log"); ok {
		r.Name = name
	} else if identify(os.Stdout) != baseline.Output && output != os.DevNull {
		r.Unsupported = "something uses its output"
	}
	if input, _ := os.Readlink("/proc/self/fd/0"); input != os.DevNull && r.Unsupported == "" {
		r.Unsupported = "it gets input"
	}
	if r.Unsupported == "" {
		r.Unsupported = runsOther(ancestors(), filepath.Base(path))
	}
	line, err := json.Marshal(r)
	if err != nil {
		return false, err
	}
	return true, errors.Join(appendLines(s.state(testrun.RunsFile), string(line)))
}

// runsOther returns why a program isn't a test by itself, given what runs it.
func runsOther(ancestors [][]string, program string) string {
	negated := regexp.MustCompile(`(?:^|[;&|({\n]|\bif|\bthen|\bdo)\s*!\s+\S*` + regexp.QuoteMeta(program) + `\b`)
	for _, args := range ancestors {
		name := filepath.Base(args[0])
		if isBuildTool(name) {
			return ""
		}
		if !strings.HasSuffix(name, "sh") {
			return "another program runs it"
		}
		script := slices.IndexFunc(args[1:], func(a string) bool { return !strings.HasPrefix(a, "-") })
		if script < 0 || slices.ContainsFunc(args[1:], func(a string) bool { return len(a) > 1 && a[0] == '-' && a[1] != '-' && strings.HasSuffix(a, "c") }) {
			// A command of the makefile.
			if negated.MatchString(strings.Join(args, "\n")) {
				return "it needs to fail"
			}
			continue
		}
		if filepath.Base(args[script+1]) != "test-driver" {
			return "a script runs it"
		}
		for i, a := range args {
			if a == "--expect-failure" && i+1 < len(args) && args[i+1] == "yes" {
				return "it needs to fail"
			}
		}
	}
	return "something else than Make runs it"
}

// changedVariables returns those that a makefile sets for tests.
func changedVariables(before, now []string) map[string]string {
	result := map[string]string{}
	for _, v := range now {
		name, value, _ := strings.Cut(v, "=")
		switch name {
		case testrun.Variable, "_", "LD_LIBRARY_PATH", "MAKELEVEL", "MAKEFLAGS", "MAKEOVERRIDES", "MAKE_TERMERR", "MAKE_TERMOUT", "MFLAGS", "OLDPWD", "PWD", "SHLVL":
			continue
		}
		if !slices.Contains(before, v) {
			result[name] = value
		}
	}
	return result
}
