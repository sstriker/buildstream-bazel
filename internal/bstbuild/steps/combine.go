package steps

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// Converted returns the directory that the converter wrote, or why there is none.
func Converted(attempts []string) (string, error) {
	last := Final(attempts)
	if last == "" {
		return "", unfinished(attempts)
	}
	last += "/result"
	failure, err := readFailure(last)
	if err != nil || failure == nil {
		return last, err
	}
	messages, err := os.ReadFile(last + "/messages")
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	return "", fmt.Errorf("can't be converted: %s: %s\n%s", failure.Code, failure.Message, messages)
}

// Interface copies what others use of an element that got converted.
func Interface(attempts []string, output string) error {
	last, err := Converted(attempts)
	if err != nil {
		return err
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
	return fmt.Errorf("%d attempts weren't enough, the last one needed %q", len(attempts), all)
}

// CombineInputs are for programs that create an element out of others.
type CombineInputs struct {
	// Program is build-element, build-image, filter-interface or inspect-compiler.
	Program string `json:"program"`
	// Tracer is the path of build-tracer, for inspect-compiler.
	Tracer  string         `json:"tracer"`
	Element map[string]any `json:"element"`
	// Sources has those of the element, if any, and SourcePrograms what stages these.
	Sources        string   `json:"sources"`
	SourcePrograms []string `json:"source_programs"`
	Rootfs         string   `json:"rootfs"`
	// Artifacts has the paths of the others, by name.
	Artifacts map[string]string `json:"artifacts"`
	// Interface is that of what a filter element filters, for filter-interface.
	Interface string `json:"interface"`
}

// Combine runs commands that don't compile the element, or none at all.
func Combine(in *CombineInputs, output string, log *os.File) error {
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp(root, ".combine-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	absolute := func(name string) string {
		if filepath.IsAbs(name) {
			return name
		}
		return root + "/" + name
	}
	if err := pyjson.WriteFile(work+"/element.json", in.Element); err != nil {
		return err
	}
	var arguments []string
	if in.Interface != "" {
		arguments = []string{"element.json", "", absolute(in.Interface), absolute(output)}
	} else {
		if in.Tracer != "" {
			arguments = append(arguments, "-tracer", absolute(in.Tracer))
		}
		for _, directory := range in.SourcePrograms {
			arguments = append(arguments, "-source-programs", absolute(directory))
		}
		arguments = append(arguments, "element.json", absolute(in.Sources), absolute(in.Rootfs), absolute(output))
		for _, name := range artifact.SortedKeys(in.Artifacts) {
			arguments = append(arguments, name+"="+absolute(in.Artifacts[name]))
		}
	}
	command := exec.Command(absolute(in.Program), arguments...)
	command.Dir = work
	if messages, err := command.CombinedOutput(); err != nil {
		_, _ = log.Write(messages)
		return fmt.Errorf("%s: %w", filepath.Base(in.Program), err)
	}
	return nil
}
