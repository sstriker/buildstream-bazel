package steps

import (
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// ProvideInputs are what attempts can ask for, and the outputs of those that did.
type ProvideInputs struct {
	Previous []string `json:"previous"`
	// Complete is the output of narrow-sources with all code.
	Complete string `json:"complete"`
	// GitDescription and GitRepository are its outputs about Git, if there are repositories.
	GitDescription string `json:"git_description"`
	GitRepository  string `json:"git_repository"`
	// Artifacts has the paths of those that attempts don't have themselves, by name.
	Artifacts map[string]string `json:"artifacts"`
	// Everything is whether to give all of the sources, for the last attempt.
	Everything bool `json:"everything"`
}

// Provide copies what the previous attempts turned out to need:
//
//	kept/      sources
//	complete/  the output of narrow-sources with all code, if that could be necessary
//	git/       descriptions.json and repositories/
//	artifacts/ those of other elements, by name
//	skipped    exists instead of the others if an earlier attempt is final
func Provide(in *ProvideInputs, output string) error {
	if err := os.MkdirAll(output, 0o755); err != nil {
		return err
	}
	if Final(in.Previous) != "" {
		return writeEmpty(output + "/skipped")
	}
	needsCode := in.Everything
	needed := map[string]bool{}
	for _, previous := range in.Previous {
		needsCode = needsCode || artifact.Exists(previous+"/needs_code")
		names, err := readNames(previous + "/built.json")
		if err != nil {
			return err
		}
		for _, name := range names {
			needed[name] = true
		}
	}
	return errors.Join(in.copySources(needsCode, output), in.copyGit(needed, output), in.copyArtifacts(needed, output))
}

func (in *ProvideInputs) copyArtifacts(needed map[string]bool, output string) error {
	for _, name := range artifact.SortedKeys(needed) {
		if in.Artifacts[name] == "" {
			continue
		}
		if err := files.CopyTree(in.Artifacts[name], output+"/artifacts/"+name); err != nil {
			return err
		}
	}
	return nil
}

func (in *ProvideInputs) copySources(needsCode bool, output string) error {
	if needsCode {
		return files.CopyTree(in.Complete, output+"/complete")
	}
	for _, previous := range in.Previous {
		names, err := readNames(previous + "/result/needed_sources.json")
		if err != nil {
			return err
		}
		for _, name := range names {
			name = pyjson.Decode(name)
			if err := files.CopyContents(in.Complete+"/tree/"+name, output+"/kept/"+name); err != nil {
				return err
			}
		}
	}
	return nil
}

func (in *ProvideInputs) copyGit(needed map[string]bool, output string) error {
	if in.GitDescription == "" {
		return nil
	}
	if err := os.MkdirAll(output+"/git", 0o755); err != nil {
		return err
	}
	if needed[gitDescription] || in.Everything {
		if err := files.CopyContents(in.GitDescription+"/descriptions.json", output+"/git/descriptions.json"); err != nil {
			return err
		}
	}
	if needed[gitRepository] || in.Everything {
		return files.CopyTree(in.GitRepository+"/repositories", output+"/git/repositories")
	}
	return nil
}

// Interface copies what others use of an element that got converted.
func Interface(attempts []string, output string) error {
	last := Final(attempts)
	if last == "" {
		return unfinished(attempts)
	}
	last += "/result"
	if artifact.Exists(last + "/failure.json") {
		var failure struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		if err := pyjson.ReadFile(last+"/failure.json", &failure); err != nil {
			return err
		}
		return fmt.Errorf("can't be converted: %s: %s", failure.Code, failure.Message)
	}
	if !artifact.Exists(last + "/interface/complete") {
		return errors.New("the conversion can't tell what this installs")
	}
	return files.CopyTree(last+"/interface", output)
}

// unfinished tells what the last attempt still asked for.
func unfinished(attempts []string) error {
	var all []string
	for _, name := range []string{"built.json", "result/needed_sources.json", "result/needed_headers.json"} {
		names, err := readNames(attempts[len(attempts)-1] + "/" + name)
		if err != nil {
			return err
		}
		all = append(all, names...)
	}
	all = slices.DeleteFunc(all, func(name string) bool { return name == "" })
	return fmt.Errorf("%d attempts weren't enough, the last one needed %q", len(attempts), all)
}
