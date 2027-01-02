// Package authored describes what an element installs that has BUILD files of its own, so that
// others can use it like one that got converted.
package authored

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/introspect"
)

// File is one that the element installs.
type File struct {
	// Source is its path, or empty if something has to build it first. Others get a
	// placeholder for that, so don't wait for it unless they need what is in there.
	Source string `json:"source"`
	// Mode is in octal, or empty for the default.
	Mode string `json:"mode"`
}

// Installed is all that an element installs. Names are absolute, or relative to the root.
type Installed struct {
	Directories []string          `json:"directories"`
	Files       map[string]File   `json:"files"`
	Links       map[string]string `json:"links"`
	// Public is what the element tells others, such as how to split it.
	Public map[string]any `json:"public"`
}

// clean returns a name relative to the root.
func clean(name string) (string, error) {
	result := strings.TrimPrefix(path.Clean("/"+name), "/")
	if result == "" || strings.Contains("/"+name+"/", "/../") {
		return "", fmt.Errorf("%q is not a place to install something", name)
	}
	return result, nil
}

func (f *File) isProgram() (bool, error) {
	if f.Mode == "" {
		return false, nil
	}
	mode, err := strconv.ParseUint(f.Mode, 8, 32)
	return mode&0o111 != 0, err
}

// kindOf returns the kind of a placeholder.
func kindOf(name string, isProgram bool) string {
	switch {
	case bstbuild.LibraryName(name) != "":
		return "library"
	case isProgram:
		return "program"
	}
	return "file"
}

// Describe writes the interface of the element, which assemble-artifact can turn into its
// artifact.
func Describe(installed *Installed, output string) error {
	root, err := os.MkdirTemp("", "authored-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)
	result := &introspect.Interface{
		Directory: output, Placeholders: map[string]string{}, Generated: map[string]string{}, Needed: map[string][]string{}, Targets: map[string]string{},
	}
	for _, original := range installed.Directories {
		name, err := clean(original)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
			return err
		}
	}
	for original, file := range installed.Files {
		name, err := clean(original)
		if err != nil {
			return err
		}
		if err := file.install(result, root, name); err != nil {
			return fmt.Errorf("%s: %w", original, err)
		}
	}
	for original, target := range installed.Links {
		name, err := clean(original)
		if err != nil {
			return err
		}
		full := filepath.Join(root, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(full), 0o755), os.Symlink(target, full)); err != nil {
			return err
		}
	}
	if err := errors.Join(os.MkdirAll(output, 0o755), artifact.Collect(root, output, installed.Public)); err != nil {
		return err
	}
	return result.Write(nil)
}

func (f *File) install(result *introspect.Interface, root, name string) error {
	isProgram, err := f.isProgram()
	if err != nil {
		return err
	}
	full := filepath.Join(root, name)
	if f.Source == "" {
		result.Placeholders[name] = kindOf(name, isProgram)
		if err := errors.Join(os.MkdirAll(filepath.Dir(full), 0o755), os.WriteFile(full, nil, 0o644)); err != nil {
			return err
		}
	} else {
		if artifact.IsDirectory(f.Source) {
			return errors.New("this is a directory, so there is no telling which files it has")
		}
		if err := files.CopyContents(f.Source, full); err != nil {
			return err
		}
	}
	if isProgram {
		return os.Chmod(full, 0o755)
	}
	return os.Chmod(full, 0o644)
}
