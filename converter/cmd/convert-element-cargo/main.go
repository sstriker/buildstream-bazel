// convert-element-cargo converts a project that Cargo builds to Bazel. Like
// the ones for CMake and Meson, it asks the build system itself: Cargo prints
// which crates it would compile, with which features and dependencies. Nothing
// gets compiled, and the result only depends on the sources and the arguments.
//
//	cargo build --unit-graph  ─┐
//	cargo metadata            ─┴▶ lower ─▶ ir.Package ─▶ BUILD.bazel
//
// It can be given the arguments of cargo install as well, which are translated
// to those of cargo build.
//
// The rules are those of rules_rust. In contrast to the other converters, it
// writes a BUILD file for every package that Cargo uses, next to its
// Cargo.toml. Dependencies need to be part of the sources, as is the case after
// `cargo vendor`.
//
// Build scripts run as part of the build, by means of cargo_build_script().
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/sstriker/buildstream-bazel/converter/emit/bazel"
	"github.com/sstriker/buildstream-bazel/converter/internal/failure"
	"github.com/sstriker/buildstream-bazel/internal/bazelidiom"
)

const (
	exitTier1 = 1
	exitUsage = 64
	exitTier2 = 65
)

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

type args struct {
	sourceRoot, directory, outRoot, outFailure, outReport string
	cargo, packagePath, unitGraph, metadata               string
	testUnitGraph                                         string
	command                                               []string
	outIdiom                                              string
}

// report is what others need to know about the result.
type report struct {
	// Targets has the labels of what the command would build.
	Targets []string `json:"targets"`
	// Tests has the ones of what `cargo test` would run.
	Tests []string `json:"tests"`
	// NoTests is why there are none, if Cargo can't tell.
	NoTests string `json:"no_tests,omitempty"`
}

func main() {
	a := args{}
	fs := flag.NewFlagSet("convert-element-cargo", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: convert-element-cargo --source-root=<dir> [options] [-- <arguments of cargo>...]")
		fs.PrintDefaults()
	}
	fs.StringVar(&a.sourceRoot, "source-root", "", "directory that has all sources, including those of dependencies (required)")
	fs.StringVar(&a.directory, "directory", "", "directory in which to run cargo; that of the sources by default")
	fs.StringVar(&a.outRoot, "out-root", "", "directory to write BUILD.bazel files to, with the same layout as the sources; the sources themselves by default")
	fs.StringVar(&a.outFailure, "out-failure", "", "write Tier-1 failure JSON here (optional)")
	fs.StringVar(&a.outReport, "out-report", "", "write the labels of what cargo would build here, as JSON (optional)")
	fs.StringVar(&a.outIdiom, "audit-bazel-idiom-report", "", "write what isn't idiomatic about the output here, as JSON (optional). It gets printed in any case")
	fs.StringVar(&a.cargo, "cargo", "cargo", "the program to run")
	fs.StringVar(&a.packagePath, "bazel-package-path", "", "path of the Bazel package that the source root corresponds to, such as elements/foo")
	fs.StringVar(&a.unitGraph, "unit-graph", "", "read the unit graph from this file instead of running cargo (testing)")
	fs.StringVar(&a.metadata, "metadata", "", "likewise, for the output of cargo metadata")
	fs.StringVar(&a.testUnitGraph, "test-unit-graph", "", "likewise, for the output of cargo test --unit-graph (optional)")
	_ = fs.Parse(os.Args[1:])
	if a.command = fs.Args(); len(a.command) == 0 {
		a.command = []string{"build", "--release"}
	}
	if a.sourceRoot == "" || (a.unitGraph == "") != (a.metadata == "") {
		fs.Usage()
		os.Exit(exitUsage)
	}
	if err := run(a); err != nil {
		if failure.ReportTier1(err, "convert-element-cargo", a.outFailure, true) {
			os.Exit(exitTier1)
		}
		os.Exit(exitTier2)
	}
}

func run(a args) error {
	root, err := filepath.Abs(a.sourceRoot)
	if err != nil {
		return err
	}
	if root, err = filepath.EvalSymlinks(root); err != nil {
		return err
	}
	if a.outRoot == "" {
		a.outRoot = root
	}
	if a.directory == "" {
		a.directory = root
	}
	var graph *unitGraph
	var meta *metadata
	var result report
	if a.unitGraph != "" {
		tests := &unitGraph{}
		graph, meta = &unitGraph{}, &metadata{}
		for path, value := range map[string]any{a.unitGraph: graph, a.metadata: meta, a.testUnitGraph: tests} {
			if path == "" {
				continue
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if err := json.Unmarshal(body, value); err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
		}
		graph.addTests(tests)
	} else {
		graph, meta, result.NoTests, err = runCargo(context.Background(), cargoOptions{
			Cargo: a.cargo, Directory: a.directory, Command: a.command, Stderr: os.Stderr})
		if err != nil {
			return failure.New(cargoFailed, "%v", err)
		}
	}
	if graph.Version != 1 {
		return failure.New(cargoFailed, "cargo has version %d of the unit graph, instead of 1", graph.Version)
	}
	packages, err := lower(graph, meta, lowerOptions{SourceRoot: root, PackagePath: a.packagePath}, &result)
	if err != nil {
		return err
	}
	if a.outReport != "" {
		body, err := json.MarshalIndent(result, "", " ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(a.outReport, append(body, '\n'), 0o644); err != nil {
			return err
		}
	}
	var bodies [][]byte
	for _, dir := range slices.Sorted(maps.Keys(packages)) {
		pkg := packages[dir]
		body, err := bazel.EmitWithOptions(pkg, bazel.Options{
			Header: "# Generated by convert-element-cargo. DO NOT EDIT.\n\n",
		})
		if err != nil {
			return fmt.Errorf("%s: %w", dir, err)
		}
		path := filepath.Join(a.outRoot, dir, "BUILD.bazel")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, body, 0o644); err != nil {
			return err
		}
		bodies = append(bodies, body)
	}
	return bazelidiom.Report(bodies, os.Stderr, a.outIdiom)
}
