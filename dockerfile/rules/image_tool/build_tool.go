package main

// This part of the program takes the place of cmake, make and ninja while a
// conversion runs the commands of a RUN instruction, depending on the name it has.
//
// CMake configures the project as usual, after which convert-element-cmake
// writes the targets for Bazel. Instead of building these, each file that the
// project would build becomes a placeholder. That is a script with the name of
// the target, so that commands can still install, copy or rename it. If one
// needs more than that, or if anything else isn't supported, the file "refused"
// says so, and the instruction needs to run as it is.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// shared has the files that this shares with convert.go:
//
//	bin/            this program, by the names of those that it replaces
//	tools/          convert-element-cmake, and Ninja, which that needs
//	roots.json      directories that consist of files of the build context
//	output/         what the converter writes
//	refused.json    why the conversion isn't possible
const shared = "/run/convert"

// api is where CMake describes the project, relative to its build directory.
const api = ".cmake/api/v1"

type refusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (r refusal) Error() string { return r.Message }

func refuse(code, format string, arguments ...any) error {
	return refusal{Code: code, Message: fmt.Sprintf(format, arguments...)}
}

func buildTool(name string, arguments []string) {
	var err error
	switch name {
	case "placeholder":
		err = refuse("runs-result", "A command runs %s, which the project builds", strings.Join(arguments, " "))
	case "cmake":
		err = cmake(arguments)
	default:
		err = build(name, arguments)
	}
	var status *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &status):
		os.Exit(status.ExitCode())
	default:
		fmt.Fprintln(os.Stderr, "image-tool:", err)
		r := refusal{Code: "error", Message: err.Error()}
		errors.As(err, &r)
		if data, err := json.Marshal(r); err == nil {
			_ = os.WriteFile(shared+"/refused.json", data, 0o644)
		}
		os.Exit(113)
	}
}

// original returns the path of the program that this one takes the place of.
func original(name string) (string, error) {
	for _, d := range filepath.SplitList(os.Getenv("PATH")) {
		path := filepath.Join(d, name)
		if info, err := os.Stat(path); d != shared+"/bin" && err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return path, nil
		}
	}
	return "", refuse("no-"+name, "The image doesn't have %s", name)
}

func run(program string, environment []string, arguments ...string) error {
	command := exec.Command(program, arguments...)
	command.Env = append(os.Environ(), environment...)
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	return command.Run()
}

func runOriginal(name string, arguments []string) error {
	path, err := original(name)
	if err != nil {
		return err
	}
	return run(path, nil, arguments...)
}

func cmake(arguments []string) error {
	for i, a := range arguments {
		switch a {
		case "--build":
			if len(arguments) == i+1 {
				return refuse("arguments", "--build has no directory")
			}
			return build("cmake", append([]string{"-C", arguments[i+1]}, arguments[i+2:]...))
		case "--install", "-E", "-P", "-N", "--version", "--help", "--find-package":
			return runOriginal("cmake", arguments)
		}
	}
	if len(arguments) == 0 {
		return runOriginal("cmake", arguments)
	}
	return configure(arguments)
}

// directories returns those of the build and, if the arguments have it, the sources.
func directories(arguments []string) (build, source string) {
	build = "."
	for i := 0; i < len(arguments); i++ {
		a := arguments[i]
		for flag, target := range map[string]*string{"-B": &build, "-S": &source} {
			if a == flag && i+1 < len(arguments) {
				*target = arguments[i+1]
			} else if strings.HasPrefix(a, flag) && a != flag {
				*target = a[2:]
			}
		}
		switch {
		case slices.Contains([]string{"-A", "-B", "-C", "-D", "-G", "-S", "-T", "-U", "--preset", "--toolchain"}, a):
			i++
		case !strings.HasPrefix(a, "-"):
			if _, err := os.Stat(a + "/CMakeCache.txt"); err == nil {
				build = a
			}
		}
	}
	return build, source
}

func configure(arguments []string) error {
	output := shared + "/output"
	if _, err := os.Stat(output); err == nil {
		return refuse("several-projects", "CMake configures more than one project")
	}
	for _, a := range arguments {
		if strings.HasPrefix(a, "--preset") {
			return refuse("preset", "Presets are not supported, as they determine the build directory")
		}
	}
	directory, _ := directories(arguments)
	if err := os.MkdirAll(filepath.Join(directory, api, "query"), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(directory, api, "query/codemodel-v2"), nil, 0o644); err != nil {
		return err
	}
	if err := runOriginal("cmake", arguments); err != nil {
		return err
	}
	model, err := readModel(directory)
	if err != nil {
		return err
	}
	root, err := rootOf(model.Paths.Source)
	if err != nil {
		return err
	}
	return runConverter(root, output, arguments)
}

// rootOf returns the directory of the build context that has the project.
func rootOf(source string) (string, error) {
	var roots []string
	if err := readJSON(shared+"/roots.json", &roots); err != nil {
		return "", err
	}
	result := ""
	for _, r := range roots {
		if (source == r || strings.HasPrefix(source, strings.TrimSuffix(r, "/")+"/")) && len(r) > len(result) {
			result = r
		}
	}
	if result == "" {
		return "", refuse("not-in-context", "%s isn't part of the build context", source)
	}
	return result, nil
}

func runConverter(root, output string, arguments []string) error {
	if err := os.MkdirAll(output+"/files/config", 0o755); err != nil {
		return err
	}
	// The converter runs CMake itself, with Ninja.
	var path []string
	for _, d := range filepath.SplitList(os.Getenv("PATH")) {
		if d != shared+"/bin" {
			path = append(path, d)
		}
	}
	path = append(path, shared+"/tools")
	err := run(shared+"/tools/convert-element-cmake", []string{"PATH=" + strings.Join(path, ":")}, append([]string{
		"--element-source-root=" + root,
		"--bazel-package-path=",
		"--allow-cmake-version-mismatch",
		"--cmake-script-bake",
		"--detect-fused-sources",
		"--split-packages",
		"--out-build=" + output + "/files/BUILD.bazel",
		"--out-config-settings=" + output + "/files/config/BUILD.bazel",
		"--out-exports=" + output + "/exports.json",
		"--out-failure=" + output + "/failure.json",
		"--",
	}, arguments...)...)
	data, readErr := os.ReadFile(output + "/failure.json")
	if readErr == nil {
		var failure refusal
		if json.Unmarshal(data, &failure) == nil && failure.Code != "" {
			return failure
		}
	}
	if err != nil {
		return refuse("converter-error", "convert-element-cmake failed: %v", err)
	}
	return os.WriteFile(output+"/root", []byte(root), 0o644)
}

type model struct {
	Paths struct {
		Source string `json:"source"`
	} `json:"paths"`
	Configurations []struct {
		Targets []struct {
			JSONFile string `json:"jsonFile"`
		} `json:"targets"`
	} `json:"configurations"`
	directory string
}

type target struct {
	Name      string `json:"name"`
	Type      string `json:"type"`
	Artifacts []struct {
		Path string `json:"path"`
	} `json:"artifacts"`
}

// readModel returns nil if CMake didn't create the directory.
func readModel(directory string) (*model, error) {
	reply := filepath.Join(directory, api, "reply")
	indices, _ := filepath.Glob(reply + "/index-*.json")
	if len(indices) == 0 {
		return nil, nil
	}
	var index struct {
		Reply map[string]struct {
			JSONFile string `json:"jsonFile"`
		} `json:"reply"`
	}
	if err := readJSON(slices.Max(indices), &index); err != nil {
		return nil, err
	}
	result := &model{directory: reply}
	return result, readJSON(filepath.Join(reply, index.Reply["codemodel-v2"].JSONFile), result)
}

// goals are arguments of a build tool.
type goals struct {
	directory string
	names     []string
	// options are values that make takes as <name>=<value>.
	options []string
}

func parseGoals(name string, arguments []string) (goals, error) {
	result := goals{directory: "."}
	for i := 0; i < len(arguments); i++ {
		a := arguments[i]
		value := func() string {
			if i++; i < len(arguments) {
				return arguments[i]
			}
			return ""
		}
		switch {
		case a == "--":
			// Arguments that cmake --build passes on, such as -j4.
		case a == "-C" || a == "--directory":
			result.directory = value()
		case a == "--config":
			value()
		case a == "--target" || a == "-t" && name == "cmake":
			result.names = append(result.names, value())
		case a == "-j" || a == "--parallel" || a == "-l":
			// The number is optional.
			if i+1 < len(arguments) && strings.Trim(arguments[i+1], "0123456789") == "" {
				i++
			}
		case strings.HasPrefix(a, "-j"), strings.HasPrefix(a, "--parallel="), strings.HasPrefix(a, "--jobs="),
			a == "-v", a == "--verbose", a == "-s", a == "--silent", a == "-k", a == "--quiet", a == "--no-print-directory":
		case strings.HasPrefix(a, "-"):
			return result, refuse("arguments", "%s has the unknown argument %s", name, a)
		case strings.Contains(a, "="):
			result.options = append(result.options, a)
		default:
			result.names = append(result.names, a)
		}
	}
	return result, nil
}

func build(name string, arguments []string) error {
	g, parseErr := parseGoals(name, arguments)
	m, err := readModel(g.directory)
	if err != nil {
		return err
	}
	if m == nil {
		// A project that doesn't use CMake.
		if name == "cmake" {
			return refuse("not-configured", "%s has no configured project", g.directory)
		}
		return runOriginal(name, arguments)
	}
	if parseErr != nil {
		return parseErr
	}
	if len(g.names) == 0 {
		g.names = []string{"all"}
	}
	var install []string
	for _, goal := range g.names {
		switch goal {
		case "all":
		case "install":
			install = append(install, "--install", g.directory)
		case "install/strip":
			return refuse("strip", "Results get stripped, which needs to be done after building them")
		default:
			return refuse("goal", "%s builds just %s", name, goal)
		}
	}
	if err := m.write(g.directory); err != nil {
		return err
	}
	if len(install) == 0 {
		return nil
	}
	path, err := original("cmake")
	if err != nil {
		return err
	}
	return run(path, g.options, install...)
}

// write creates the placeholders.
func (m *model) write(directory string) error {
	if len(m.Configurations) != 1 {
		return refuse("configurations", "The project has %d configurations", len(m.Configurations))
	}
	for _, reference := range m.Configurations[0].Targets {
		var t target
		if err := readJSON(filepath.Join(m.directory, reference.JSONFile), &t); err != nil {
			return err
		}
		mode := os.FileMode(0o755)
		switch t.Type {
		case "EXECUTABLE":
		case "STATIC_LIBRARY":
			mode = 0o644
		case "SHARED_LIBRARY", "MODULE_LIBRARY":
			return refuse("shared-library", "%s is a shared library, which is not supported yet", t.Name)
		default:
			continue
		}
		for _, a := range t.Artifacts {
			path := a.Path
			if !filepath.IsAbs(path) {
				path = filepath.Join(directory, path)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(path, []byte("#!"+placeholder+"\n"+t.Name+"\n"), mode); err != nil {
				return err
			}
		}
	}
	return nil
}

// placeholder is what convert.go recognizes placeholders by.
const placeholder = shared + "/bin/placeholder"
