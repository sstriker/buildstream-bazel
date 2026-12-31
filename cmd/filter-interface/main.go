// Command filter-interface creates the interface of a filter element, out of that of the
// element it filters.
//
//	filter-interface <element.json> <repository> <interface> <output>
//
// A filter element only selects files of another by their path. As interfaces have the
// same paths as artifacts, the same goes for these. So nothing has to be built to tell
// what a filter element installs. For the format, see internal/bstbuild/introspect. The
// repository is that of the converted element that gets filtered.
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/program"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

func filter(log *os.File, element, repository, source, output string) error {
	e := &bstbuild.Element{}
	if err := pyjson.ReadFile(element, e); err != nil {
		return err
	}
	var err error
	if output, err = filepath.Abs(output); err != nil {
		return err
	}
	if err := os.MkdirAll(output, 0o755); err != nil {
		return err
	}
	a, err := artifact.Load(source)
	if err != nil {
		return err
	}
	// Nothing here depends on what is in the files.
	a.Interface = nil
	b, err := bstbuild.New(e, bstbuild.Paths{Output: output}, map[string]*artifact.Artifact{e.Layout[0].Elements[0]: a}, log)
	if err != nil {
		return err
	}
	if _, err := b.Execute(bstbuild.Filter); err != nil {
		return err
	}
	paths, err := (&artifact.Artifact{Path: output}).Files()
	if err != nil {
		return err
	}
	selected := map[string]bool{}
	for _, name := range paths {
		selected[name] = true
	}
	return writeInterface(selected, repository, source, output)
}

func writeInterface(selected map[string]bool, repository, source, output string) error {
	var placeholders, generated, targets map[string]string
	var needed map[string][]string
	if err := errors.Join(
		pyjson.ReadFile(source+"/placeholders.json", &placeholders),
		pyjson.ReadFile(source+"/generated.json", &generated),
		pyjson.ReadFile(source+"/needed.json", &needed),
		pyjson.ReadFile(source+"/targets.json", &targets),
	); err != nil {
		return err
	}
	selectedPlaceholders, selectedGenerated, selectedNeeded := map[string]string{}, map[string]string{}, map[string][]string{}
	for name, kind := range placeholders {
		if selected[name] {
			selectedPlaceholders[name] = kind
		}
	}
	for name := range generated {
		if selected[name] {
			// This is where convert-element has these.
			selectedGenerated[name] = "@" + repository + "//:conversion/installed/" + name
		}
	}
	selectedTargets := map[string]string{}
	for name, label := range targets {
		if selected[name] {
			if strings.HasPrefix(label, "//") {
				label = "@" + repository + label
			}
			selectedTargets[name] = label
		}
	}
	for name, others := range needed {
		if !selected[name] {
			continue
		}
		selectedNeeded[name] = []string{}
		for _, other := range others {
			if selected[other] {
				selectedNeeded[name] = append(selectedNeeded[name], other)
			}
		}
	}
	if err := errors.Join(
		pyjson.WriteFile(output+"/placeholders.json", selectedPlaceholders),
		pyjson.WriteFile(output+"/generated.json", selectedGenerated),
		pyjson.WriteFile(output+"/needed.json", selectedNeeded),
		pyjson.WriteFile(output+"/targets.json", selectedTargets),
		// Those of libraries that didn't get selected do no harm.
		files.CopyContents(source+"/uses.json", output+"/uses.json"),
	); err != nil {
		return err
	}
	if !artifact.Exists(source + "/complete") {
		return nil
	}
	return files.CopyContents(source+"/complete", output+"/complete")
}

func main() {
	program.Main(func(log *os.File) error {
		if len(os.Args) != 5 {
			return fmt.Errorf("usage: %s <element.json> <repository> <interface> <output>", os.Args[0])
		}
		return filter(log, os.Args[1], os.Args[2], os.Args[3], os.Args[4])
	})
}
