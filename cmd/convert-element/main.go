// Command convert-element writes the BUILD files of a BuildStream element.
//
//	convert-element <options.json> <rootfs> [<convert-element-trace>]
//
// The current directory is the repository of the element. This adds its sources, and:
//
//	BUILD.bazel                rules for these
//	conversion/exports.json    labels of the libraries that the element installs
//	conversion/installed       the headers that it installs
//	conversion/report.json     what became of the libraries and programs
//
// The converter for the build system of the element has run already if there is one, as
// internal/bstbuild/introspect describes. For other elements, conversion is based on a
// recording of their own commands, as described in internal/bstbuild/record.go. Elements
// that don't compile anything only provide what they install.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/program"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/sandbox"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/source"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

const (
	exportsFile = "conversion/exports.json"
	installed   = "conversion/installed"
	reportFile  = "conversion/report.json"
)

// dependency is an element that this one uses, according to the recording.
type dependency struct {
	// PackagePath is what commands of actions refer to it by, and Path where it is now.
	PackagePath string `json:"package_path"`
	Path        string `json:"path"`
	Repository  string `json:"repository"`
}

type options struct {
	// Artifact is what the element installs, or the interface that tells.
	Artifact      string `json:"artifact"`
	ArtifactLabel string `json:"artifact_label"`
	// AssemblingProgram and InterfaceLabel are for the target that puts it together.
	AssemblingProgram string `json:"assembling_program"`
	InterfaceLabel    string `json:"interface_label"`
	Converter         string `json:"converter"`
	// Dependencies are only there with a recording.
	Dependencies  map[string]dependency `json:"dependencies"`
	Element       *bstbuild.Element     `json:"element"`
	Introspection string                `json:"introspection"`
	PackagePath   string                `json:"package_path"`
	// Parents have the repositories of what images and filter elements consist of.
	Parents   []string `json:"parents"`
	Recording string   `json:"recording"`
	// Refusal is why the converter for the build system failed.
	Refusal         any               `json:"refusal"`
	Repositories    map[string]string `json:"repositories"`
	Repository      string            `json:"repository"`
	Sources         string            `json:"sources"`
	SourcePrograms  []string          `json:"source_programs"`
	Stage           string            `json:"stage"`
	SystemLibraries []string          `json:"system_libraries"`
	ToolchainCopts  []string          `json:"toolchain_copts"`
	WithoutLibc     bool              `json:"without_libc"`
}

// export is how other elements can refer to a target. It has more than this uses.
type export = map[string]any

type conversion struct {
	*options
	artifact *installation
	rootfs   string
	// traceConverter is the path of convert-element-trace.
	traceConverter string
	log            io.Writer

	exports []export
	// rules is what to add to the BUILD file.
	rules  []string
	report map[string]any
	// converted has the names of targets, or labels of these.
	converted []string
	// notInstalled has the labels of programs and tests that aren't part of the artifact.
	notInstalled map[string]bool
}

func (c *conversion) stageSources() error {
	temporary, err := os.MkdirTemp("", "convert-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temporary)
	here, err := os.Getwd()
	if err != nil {
		return err
	}
	stager := &source.Stager{
		Sources: c.Sources, Programs: c.SourcePrograms,
		Tools: &sandbox.Proot{Rootfs: c.rootfs, Temporary: temporary, Output: c.log},
	}
	return errors.Join(stager.Stage(c.Element.Sources, here), os.RemoveAll(".git"))
}

func (c *conversion) convert() error {
	c.report["status"], c.report["refused"] = "nothing to compile", []any{}
	var err error
	switch {
	case c.Introspection != "":
		err = c.useIntrospection()
	case c.Recording != "":
		err = c.useRecording()
	default:
		err = c.inheritExports()
	}
	if err != nil {
		return err
	}
	c.report["converted"] = append([]string{}, c.converted...)
	for _, add := range []func() error{c.addInstalled, c.addNames, c.addDistributions, c.addArtifact, c.finishBuildFile} {
		if err := add(); err != nil {
			return err
		}
	}
	return errors.Join(
		pyjson.WriteFile(exportsFile, map[string]any{
			"version": 1, "elements": []any{map[string]any{"name": c.Repository, "exports": append([]export{}, c.exports...)}},
		}),
		pyjson.WriteFile(reportFile, c.report))
}

// inheritExports adds those of the elements whose files this one consists of.
func (c *conversion) inheritExports() error {
	names := map[string]bool{}
	for name := range c.artifact.libraries() {
		names[bstbuild.LibraryName(name)] = true
	}
	for _, parent := range c.Parents {
		all, err := readExports(parent + "/" + exportsFile)
		if err != nil {
			return err
		}
		for _, e := range all {
			if !isInstalled(e) && provides(e, names) {
				c.exports = append(c.exports, e)
			}
		}
	}
	return nil
}

func run(log io.Writer, arguments []string) error {
	c := &conversion{options: &options{}, log: log, report: map[string]any{}, notInstalled: map[string]bool{}}
	if err := pyjson.ReadFile(arguments[0], c.options); err != nil {
		return err
	}
	var err error
	if c.rootfs, err = filepath.Abs(arguments[1]); err != nil {
		return err
	}
	if len(arguments) > 2 {
		c.traceConverter = arguments[2]
	} else if c.Recording != "" {
		return errors.New("converting a recording needs convert-element-trace")
	}
	if c.artifact, err = readInstallation(c.Artifact); err != nil {
		return err
	}
	if err := os.MkdirAll("conversion", 0o755); err != nil {
		return err
	}
	return c.convert()
}

func main() {
	program.Main(func(log *os.File) error {
		if len(os.Args) != 3 && len(os.Args) != 4 {
			return fmt.Errorf("usage: %s <options.json> <rootfs> [<convert-element-trace>]", os.Args[0])
		}
		return run(log, os.Args[1:])
	})
}
