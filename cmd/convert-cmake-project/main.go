// Command convert-cmake-project converts the CMake project below elements/.
//
//	convert-cmake-project <options.json> [<imports manifest>]
//
// It runs inside of the rootfs, with the repository as the current directory. This is
// equivalent to try_bazel_build() in scripts/run-survey.sh.
//
// With the option "diagnose" it is equivalent to the lenses for convertibility of that
// script instead. The reports are in conversion/, and survey.json has how much is in each.
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/program"
	"github.com/sstriker/buildstream-bazel/internal/buildfile"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

type options struct {
	// CommandSrcs has patterns of files that commands read without declaring that, by text
	// in these commands.
	CommandSrcs  map[string][]string `json:"command_srcs"`
	ConvertFlags []string            `json:"convert_flags"`
	// Diagnose has it only report what the converter can't express, instead of convert.
	Diagnose bool   `json:"diagnose"`
	Element  string `json:"element"`
	// ExternalRoot is what commands of actions refer to the repository by.
	ExternalRoot string `json:"external_root"`
	// ExtraDeps has dependencies that the project doesn't declare, by the label of a target.
	ExtraDeps     map[string][]string `json:"extra_deps"`
	InstallExport bool                `json:"install_export"`
	// Prefixes has the directories of installed projects, and a label in the repository
	// that has each.
	Prefixes map[string]string `json:"prefixes"`
	// PruneSubdirs has <CMakeLists.txt>:<subdir> pairs of calls to leave out.
	PruneSubdirs  []string          `json:"prune_subdirs"`
	QuoteIncludes []string          `json:"quote_includes"`
	ReplaceLabels map[string]string `json:"replace_labels"`
	SourceSubdir  string            `json:"source_subdir"`
	SplitPackages bool              `json:"split_packages"`
}

type conversion struct {
	options
	log *os.File
	// project is the package, of which root is the absolute path. CMakeLists.txt is in source.
	project, root, source string
	manifest              string
	umbrellas             map[string]umbrella
	// commandSrcs has the labels for CommandSrcs.
	commandSrcs map[string][]string
}

func (c *conversion) prune() error {
	for _, pair := range c.PruneSubdirs {
		lists, subdir, _ := strings.Cut(pair, ":")
		name := path.Join(c.root, lists)
		data, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		call := regexp.MustCompile(`(?m)^(\s*)(add_subdirectory\(` + regexp.QuoteMeta(subdir) + `\))`)
		if !call.Match(data) {
			return fmt.Errorf("%s has no add_subdirectory(%s)", lists, subdir)
		}
		if err := os.WriteFile(name, call.ReplaceAll(data, []byte("${1}# pruned: ${2}")), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// run runs a command, with its output in a file that the repository has.
func run(log string, command ...string) error {
	file, err := os.Create("conversion/" + log)
	if err != nil {
		return err
	}
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Stdout, cmd.Stderr = file, file
	return errors.Join(cmd.Run(), file.Close())
}

var configurationTypes = regexp.MustCompile(`(?m)^CMAKE_CONFIGURATION_TYPES[^=]*=(.*)$`)

// buildTypes returns the ones that the project declares, or CMake's own if it has none.
func (c *conversion) buildTypes() (string, error) {
	build, err := os.MkdirTemp("", "detect-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(build)
	if err := run("detect.log", "cmake", "-S", c.source, "-B", build, "-G", "Ninja Multi-Config"); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return "", nil
		}
		return "", err
	}
	data, err := os.ReadFile(build + "/CMakeCache.txt")
	if err != nil {
		return "", err
	}
	if match := configurationTypes.FindSubmatch(data); match != nil {
		return strings.ReplaceAll(string(match[1]), ";", ","), nil
	}
	return "", nil
}

// command returns what a conversion and a diagnosis have in common.
func (c *conversion) command() ([]string, error) {
	command := []string{"convert-element-cmake", "--source-root", c.source}
	types, err := c.buildTypes()
	if err != nil {
		return nil, err
	}
	if types != "" {
		command = append(command, "--build-types="+types)
	}
	if c.SplitPackages {
		command = append(command, "--split-packages")
	}
	return command, nil
}

func (c *conversion) runConverter() error {
	command, err := c.command()
	if err != nil {
		return err
	}
	if c.SourceSubdir != "" {
		command = append(command, "--element-source-root", c.root)
	}
	// Bazel links cc_library() statically, so convert what CMake does for that.
	command = append(append(command, "--cmake-define", "BUILD_SHARED_LIBS=OFF"), c.ConvertFlags...)
	if c.manifest != "" {
		command = append(command, "--imports-manifest="+c.manifest)
	}
	if c.InstallExport {
		command = append(command, "--emit-install-export-config")
	}
	command = append(command,
		"--detect-fused-sources",
		"--bazel-package-path", c.project,
		"--conversion-todos-report", "conversion/todos.json",
		"--out-failure", "conversion/failure.json",
		"--out-build", c.root+"/"+buildfile.Name,
		"--out-config-settings", "config/"+buildfile.Name,
	)
	if err := pyjson.WriteFile("conversion/command.json", command); err != nil {
		return err
	}
	if err := run("convert.log", command...); err != nil {
		output, _ := os.ReadFile("conversion/convert.log")
		_, _ = c.log.Write(output)
		return fmt.Errorf("convert-element-cmake: %w", err)
	}
	return nil
}

// addDeps adds the ExtraDeps of targets in a package, and returns their labels.
func (c *conversion) addDeps(directory string, lines buildfile.Lines) ([]string, error) {
	var added []string
	return added, lines.Rules(func(begin, end int) error {
		for _, line := range lines[begin:end] {
			name, ok := strings.CutPrefix(line, `    name = "`)
			if !ok {
				continue
			}
			label := "//" + directory + ":" + strings.TrimSuffix(name, "\",\n")
			if deps, ok := c.ExtraDeps[label]; ok {
				lines.AddTo(begin, end, "deps", deps...)
				added = append(added, label)
			}
			break
		}
		return nil
	})
}

func (c *conversion) adjustBuildFiles() error {
	var extended []string
	directories, err := buildfile.Directories(c.root)
	if err != nil {
		return err
	}
	for _, directory := range directories {
		name := directory + "/" + buildfile.Name
		lines, err := buildfile.Read(name)
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(c.root, directory)
		if err != nil {
			return err
		}
		labels, err := c.addDeps(path.Join(c.project, relative), lines)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		extended = append(extended, labels...)
		if lines, err = c.adjust(lines); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if err := errors.Join(lines.Write(name), buildfile.Compact(directory)); err != nil {
			return err
		}
	}
	for label := range c.ExtraDeps {
		if !slices.Contains(extended, label) {
			return fmt.Errorf("extra_deps: there is no target %s", label)
		}
	}
	return nil
}

func convert(log *os.File, arguments []string) error {
	c := &conversion{log: log}
	if err := pyjson.ReadFile(arguments[0], &c.options); err != nil {
		return err
	}
	c.project = "elements/" + c.Element
	var err error
	if c.root, err = filepath.Abs(c.project); err != nil {
		return err
	}
	c.source = path.Join(c.root, c.SourceSubdir)
	if len(arguments) > 1 {
		c.manifest = arguments[1]
	}
	if err := os.MkdirAll("conversion", 0o755); err != nil {
		return err
	}
	steps := []func() error{
		func() error { return buildfile.DeleteForeign(c.root) }, c.prune, c.runConverter, c.writeUmbrellas, c.writeCommandSrcs, c.adjustBuildFiles,
	}
	if c.Diagnose {
		steps = []func() error{c.prune, c.diagnose}
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return err
		}
	}
	file, err := os.OpenFile(buildfile.Name, os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	return file.Close()
}

func main() {
	program.Main(func(log *os.File) error {
		if len(os.Args) != 2 && len(os.Args) != 3 {
			return fmt.Errorf("usage: %s <options.json> [<imports manifest>]", os.Args[0])
		}
		return convert(log, os.Args[1:])
	})
}
