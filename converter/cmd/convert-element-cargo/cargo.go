package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// unitGraph is what `cargo build --unit-graph` prints: everything that the
// same command without that option would run a compiler or build script for.
// Cargo has resolved features, platforms and versions at that point. Making it
// doesn't compile anything.
//
// The option is unstable, but has had the same format since it was added.
type unitGraph struct {
	Version int    `json:"version"`
	Units   []unit `json:"units"`
	Roots   []int  `json:"roots"`

	// tests are the roots that addTests added.
	tests []int
}

// addTests adds the units that `cargo test` runs, and what these need. The graph for that has
// more, such as examples.
func (g *unitGraph) addTests(other *unitGraph) {
	added := map[int]int{}
	var add func(i int) int
	add = func(i int) int {
		if at, ok := added[i]; ok {
			return at
		}
		u := other.Units[i]
		u.Dependencies = slices.Clone(u.Dependencies)
		for j := range u.Dependencies {
			u.Dependencies[j].Index = add(u.Dependencies[j].Index)
		}
		g.Units = append(g.Units, u)
		added[i] = len(g.Units) - 1
		return added[i]
	}
	for _, i := range other.Roots {
		if other.Units[i].Mode == modeTest {
			g.tests = append(g.tests, add(i))
		}
	}
}

type unit struct {
	PackageID    string       `json:"pkg_id"`
	Target       cargoTarget  `json:"target"`
	Profile      profile      `json:"profile"`
	Mode         string       `json:"mode"`
	Features     []string     `json:"features"`
	Dependencies []dependency `json:"dependencies"`
}

type cargoTarget struct {
	Kind       []string `json:"kind"`
	CrateTypes []string `json:"crate_types"`
	Name       string   `json:"name"`
	SrcPath    string   `json:"src_path"`
	Edition    string   `json:"edition"`
}

type profile struct {
	Panic string `json:"panic"`
}

type dependency struct {
	Index           int    `json:"index"`
	ExternCrateName string `json:"extern_crate_name"`
}

// Modes of units.
const (
	modeBuild          = "build"
	modeRunBuildScript = "run-custom-build"
	modeTest           = "test"
)

// metadata is what `cargo metadata` prints. It has what the unit graph lacks:
// what the manifests of packages say.
type metadata struct {
	Packages []cargoPackage `json:"packages"`
}

type cargoPackage struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Version      string   `json:"version"`
	ManifestPath string   `json:"manifest_path"`
	Links        string   `json:"links"`
	Authors      []string `json:"authors"`
	Description  string   `json:"description"`
	Homepage     string   `json:"homepage"`
	Repository   string   `json:"repository"`
	License      string   `json:"license"`
	// Source is where the package is from, unless it is part of the project.
	Source      string `json:"source"`
	RustVersion string `json:"rust_version"`
}

type cargoOptions struct {
	Cargo string
	// Directory is the one to run it in.
	Directory string
	// Command has the arguments of the invocation to convert.
	Command []string
	Stderr  io.Writer
}

// optionsWithValue are the ones of which the value can be a separate argument.
// Only those that matter for finding the end of others are listed.
var optionsWithValue = map[string]bool{
	"--artifact-dir": true, "--bench": true, "--bin": true, "--color": true,
	"--config": true, "--example": true, "--features": true, "--jobs": true,
	"--manifest-path": true, "--message-format": true, "--package": true,
	"--path": true, "--profile": true, "--root": true, "--target": true,
	"--target-dir": true, "-C": true, "-F": true, "-Z": true, "-j": true, "-p": true,
}

// irrelevant options are about where to write files, and what to print.
var irrelevant = map[string]bool{
	"--artifact-dir": true, "--color": true, "--force": true, "--jobs": true,
	"--message-format": true, "--no-track": true, "--quiet": true, "--root": true,
	"--target-dir": true, "--verbose": true, "-f": true, "-j": true, "-q": true,
	"-v": true, "-vv": true,
}

// buildArguments returns the arguments of the `cargo build` that does the same
// as a command, and the ones that `cargo metadata` needs to consider the same
// packages.
func buildArguments(command []string) (build, metadata []string, err error) {
	var subcommand string
	selected, profile := false, false
	for i := 0; i < len(command); i++ {
		arg := command[i]
		if arg == "--" {
			break // Arguments for the compiler.
		}
		if subcommand == "" && !strings.HasPrefix(arg, "-") {
			if strings.HasPrefix(arg, "+") {
				continue // Rustup's choice of toolchain.
			}
			subcommand = arg
			continue
		}
		name, value, joined := strings.Cut(arg, "=")
		if !joined && optionsWithValue[name] {
			if i++; i == len(command) {
				return nil, nil, fmt.Errorf("%s lacks a value", name)
			}
			value = command[i]
		}
		if irrelevant[name] || strings.HasPrefix(arg, "-j") {
			continue
		}
		option := []string{arg}
		if name == "--path" {
			name, value = "--manifest-path", filepath.Join(value, "Cargo.toml")
		}
		if optionsWithValue[name] {
			option = []string{name, value}
		}
		switch name {
		case "--bin", "--bins", "--example", "--examples":
			selected = true
		case "--debug":
			// The opposite of what cargo install does otherwise.
			profile = true
			continue
		case "--profile", "--release", "-r":
			profile = true
		case "--config", "--frozen", "--locked", "--manifest-path", "--offline":
			metadata = append(metadata, option...)
		}
		build = append(build, option...)
	}
	switch subcommand {
	case "build", "b":
	case "install":
		if !selected {
			build = append(build, "--bins")
		}
		if !profile {
			build = append(build, "--release")
		}
	default:
		return nil, nil, fmt.Errorf("can't convert cargo %s", strings.Join(command, " "))
	}
	return build, metadata, nil
}

// testArguments returns the arguments of the `cargo test` that is for the same packages as a
// `cargo build`. Those have tests besides the ones of the programs that a command selects.
func testArguments(build []string) []string {
	var result []string
	for i := 0; i < len(build); i++ {
		switch build[i] {
		case "--bin", "--example":
			i++
		case "--bins", "--examples", "--lib":
		default:
			result = append(result, build[i])
		}
	}
	return result
}

// runCargo asks Cargo what it would build. Not all projects provide what their tests need. In
// that case, the last result is why there are none.
func runCargo(ctx context.Context, opts cargoOptions) (*unitGraph, *metadata, string, error) {
	scratch, err := os.MkdirTemp("", "convert-element-cargo-*")
	if err != nil {
		return nil, nil, "", err
	}
	defer os.RemoveAll(scratch)
	build, meta, err := buildArguments(opts.Command)
	if err != nil {
		return nil, nil, "", err
	}
	run := func(result any, args ...string) error {
		cmd := exec.CommandContext(ctx, opts.Cargo, args...)
		var stdout bytes.Buffer
		cmd.Dir, cmd.Env = opts.Directory, cargoEnv(scratch)
		cmd.Stdout, cmd.Stderr = &stdout, opts.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("cargo %s: %w", strings.Join(args, " "), err)
		}
		return json.Unmarshal(stdout.Bytes(), result)
	}
	graph, packages := &unitGraph{}, &metadata{}
	if err := run(graph, append([]string{"build", "--unit-graph", "-Zunstable-options"}, build...)...); err != nil {
		return nil, nil, "", err
	}
	if err := run(packages, append([]string{"metadata", "--format-version=1", "--all-features"}, meta...)...); err != nil {
		return nil, nil, "", err
	}
	tests := &unitGraph{}
	if err := run(tests, append([]string{"test", "--unit-graph", "-Zunstable-options"}, testArguments(build)...)...); err != nil {
		return graph, packages, err.Error(), nil
	}
	graph.addTests(tests)
	return graph, packages, "", nil
}

// cargoEnv is controlled, like that of the other converters. Cargo only gets
// to see what is needed to find the compiler.
func cargoEnv(scratch string) []string {
	env := []string{
		"CARGO_HOME=" + filepath.Join(scratch, "home"),
		"CARGO_NET_OFFLINE=true",
		"CARGO_TARGET_DIR=" + filepath.Join(scratch, "target"),
		"HOME=" + scratch,
		"LANG=C",
		"LC_ALL=C",
		"PATH=" + os.Getenv("PATH"),
		// Permits --unit-graph. This does not affect what it contains.
		"RUSTC_BOOTSTRAP=1",
	}
	for _, name := range []string{"RUSTC", "RUSTUP_HOME", "RUSTUP_TOOLCHAIN"} {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return env
}
