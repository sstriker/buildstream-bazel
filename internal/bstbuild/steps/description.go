package steps

import (
	"errors"
	"fmt"
	"os"
	"path"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// DescriptionInputs are those of [Describe]. Paths are relative to the current directory.
type DescriptionInputs struct {
	// Attempts are those of a conversion to BUILD files, and Compiler the output of
	// inspect-compiler.
	Attempts []string `json:"attempts"`
	Compiler string   `json:"compiler"`
	// Element is what the result depends on apart from the sources, and Narrowed the output of
	// narrow-sources with those.
	Element  any    `json:"element"`
	Narrowed string `json:"narrowed"`
	// Interface is the one that the conversion to units came up with, for elements that have
	// no BUILD files.
	Interface string `json:"interface"`
	// Fallback has the attempts of such a conversion instead, if that only runs for elements
	// whose converter doesn't tell what these install.
	Fallback []string `json:"fallback"`
	// InterfaceOutput is where to write what conversions of other elements use.
	InterfaceOutput string `json:"interface_output"`
}

// Describe writes what the repository of an element consists of apart from its sources, for
// rules to load without running the conversion again:
//
//	compiler.json    what inspect-compiler found
//	introspection/   see the package introspect
//	made_from.json   the element and a digest of its sources, to tell if this is out of date
//
// An element that can't have BUILD files has the reason in introspection/failure.json. Its
// interface still tells what it installs.
func Describe(in *DescriptionInputs, output string) error {
	last := Final(in.Attempts)
	if last == "" {
		return unfinished(in.Attempts)
	}
	last += "/result"
	failure, err := readFailure(last)
	if err != nil {
		return err
	}
	digest, err := os.ReadFile(in.Narrowed + "/digest")
	if err != nil {
		return err
	}
	target := output + "/introspection"
	if err := errors.Join(
		os.MkdirAll(target, 0o755),
		files.Copy(compilerFile(in.Compiler), output+"/compiler.json"),
		pyjson.WriteFile(output+"/made_from.json", map[string]any{"element": in.Element, "sources": string(digest)}),
	); err != nil {
		return err
	}
	names, source := []string{"build_files.json", "changed", "report.json", "sandbox.json"}, last+"/interface"
	if failure != nil {
		names, source = []string{"failure.json"}, in.Interface
	}
	if len(in.Fallback) > 0 && !isDescribed(in.Attempts) {
		fallback, err := Converted(in.Fallback)
		if err != nil {
			return err
		}
		source = fallback + "/interface"
	}
	for _, name := range names {
		copyAll := files.Copy
		if name == "changed" {
			copyAll = files.CopyTree
		}
		if !artifact.Exists(last + "/" + name) {
			continue
		}
		if err := copyAll(last+"/"+name, target+"/"+name); err != nil {
			return err
		}
	}
	return errors.Join(
		files.CopyTree(source, target+"/interface"),
		files.CopyTree(source, in.InterfaceOutput),
	)
}

// Compare fails if a description isn't the same as what an earlier build stored of it.
func Compare(description string, stored []string) error {
	var different []string
	for _, directory := range stored {
		name := path.Base(directory)
		names, err := files.Different(description+"/"+name, directory)
		if err != nil {
			return err
		}
		for _, other := range names {
			different = append(different, path.Join(name, other))
		}
	}
	if len(different) == 0 {
		return nil
	}
	return fmt.Errorf("the stored description is out of date, so run update-descriptions: %s", strings.Join(different, ", "))
}

func compilerFile(directory string) string {
	return directory + "/files/compiler.json"
}

// useCompiler sets the options that depend on the compiler of the element. Targets get that
// from a toolchain, so don't refer to the elements that it consists of.
func (a *attempt) useCompiler() error {
	if a.Compiler == "" {
		return nil
	}
	missing, err := readNames(a.Compiler + "/needed.json")
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return fmt.Errorf("compilers in needed.json lacks %s", strings.Join(missing, ", "))
	}
	var compiler struct {
		Toolchain *struct {
			Links             []string `json:"links"`
			DriverProviders   []string `json:"driver_providers"`
			ImplicitProviders []string `json:"implicit_providers"`
			ProgramProviders  []string `json:"program_providers"`
		} `json:"toolchain"`
		Others []string `json:"others"`
	}
	if err := pyjson.ReadFile(compilerFile(a.Compiler), &compiler); err != nil {
		return err
	}
	// This is the same as in element_compiler.bzl and stages.bzl.
	parts := map[string]bool{}
	for _, name := range compiler.Others {
		parts[name] = true
	}
	if t := compiler.Toolchain; t != nil {
		for _, name := range t.ProgramProviders {
			// Some programs use the libraries of these.
			delete(parts, name)
		}
		for _, name := range append(t.DriverProviders, t.ImplicitProviders...) {
			parts[name] = true
		}
		a.Options["without_libc"] = len(t.Links) == 0
	}
	repositories := map[string]any{}
	all, _ := a.Options["repositories"].(map[string]any)
	for name, repository := range all {
		if !parts[name] {
			repositories[name] = repository
		}
	}
	a.Options["repositories"] = repositories
	return nil
}
