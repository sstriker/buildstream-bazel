package lower

import (
	"path/filepath"
	"strings"

	"github.com/sstriker/buildstream-bazel/converter/internal/ninja"
	"github.com/sstriker/buildstream-bazel/internal/shadow"
)

// Some projects run a generator in execute_process() to find out which files it
// writes, and then pass the same command and those files to add_custom_command().
// The splitter of tests in BDE is such a generator. Nothing is lost by ignoring the
// execute_process(): the build runs the same program in the same directory, and the
// rule for the custom command declares the outputs.

// buildCommands returns the programs that custom commands of the build run, as
// keys from commandKey.
func buildCommands(g *ninja.Graph, buildDir string) map[string]bool {
	if g == nil {
		return nil
	}
	commands := map[string]bool{}
	for _, edge := range ninja.CustomCommandEdges(g) {
		command, ok := ninja.CommandFor(g, edge)
		if !ok {
			continue
		}
		directory := buildDir
		for _, part := range strings.Split(command, " && ") {
			argv := splitShellTokens(part)
			if len(argv) == 2 && argv[0] == "cd" {
				directory = argv[1]
				continue
			}
			commands[commandKey(directory, argv)] = true
		}
	}
	return commands
}

// buildOutputs returns the files that custom commands of the build make.
func buildOutputs(g *ninja.Graph, buildDir string) map[string]bool {
	if g == nil {
		return nil
	}
	outputs := map[string]bool{}
	for _, edge := range ninja.CustomCommandEdges(g) {
		for _, out := range genruleOuts(edge, buildDir) {
			outputs[out] = true
		}
	}
	return outputs
}

// repeatedByBuild reports whether the build runs the same program as an
// execute_process() that only has files as its result.
func repeatedByBuild(call shadow.ExecuteProcessCall, commands map[string]bool) bool {
	if len(call.Commands) != 1 || call.WorkingDirectory == "" || len(call.Environment) != 0 {
		return false
	}
	for _, channel := range []string{
		call.OutputVariable, call.ResultVariable, call.ResultsVariable, call.ErrorVariable,
		call.InputFile, call.OutputFile, call.ErrorFile,
	} {
		if channel != "" {
			return false
		}
	}
	return commands[commandKey(call.WorkingDirectory, call.Commands[0])]
}

func commandKey(directory string, argv []string) string {
	return filepath.Clean(directory) + "\x00" + strings.Join(argv, "\x00")
}
