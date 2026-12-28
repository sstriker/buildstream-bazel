package main

import (
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Kinds of files in a bundle that only exist after building the project. These
// are empty: that they exist is what other projects look for while configuring.
const (
	placeholderLibrary = "library"
	placeholderProgram = "program"
	placeholderFile    = "file"
)

// Bundle tells which files in the bundle aren't the ones that get installed.
type Bundle struct {
	// Placeholders has the kinds of files that aren't built yet.
	Placeholders map[string]string `json:"placeholders"`
	// Needed has the libraries in the bundle that shared libraries link.
	Needed map[string][]string `json:"needed"`
	// Unknown are installed files for which Meson doesn't tell the content.
	Unknown []string `json:"unknown"`
}

// writeBundle creates the tree that "meson install" would, without building.
// Headers, configuration for pkg-config and anything else that exists after
// configuring are the real ones, and the rest are placeholders. Other projects
// can be configured with this, so their conversions don't depend on the code of
// this one.
func writeBundle(dir string, intro *Introspect, buildDir string) (*Bundle, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	b := &bundler{
		dir:    dir,
		result: &Bundle{Placeholders: map[string]string{}, Needed: map[string][]string{}, Unknown: []string{}},
	}
	kinds, installed := map[string]string{}, map[string]string{}
	for _, t := range intro.Targets {
		for _, output := range t.Filename {
			if kind := placeholderKind(t.Type); kind != "" {
				kinds[output] = kind
				installed[output] = installPath(intro.Installed[output])
			}
		}
	}
	for _, source := range slices.Sorted(maps.Keys(intro.Installed)) {
		if err := b.add(source, installPath(intro.Installed[source]), kinds[source]); err != nil {
			return nil, err
		}
	}
	for _, t := range intro.Targets {
		if err := b.addLinks(t); err != nil {
			return nil, err
		}
		b.addNeeded(t, buildDir, installed)
	}
	// Those of libraries are known, as they have other names for these.
	b.result.Unknown = slices.DeleteFunc(b.result.Unknown, func(path string) bool {
		_, err := os.Lstat(filepath.Join(dir, path))
		return err == nil
	})
	slices.Sort(b.result.Unknown)
	return b.result, nil
}

type bundler struct {
	dir    string
	result *Bundle
}

// installPath returns a path relative to the root of the bundle.
func installPath(destination string) string {
	return strings.TrimPrefix(filepath.Clean(destination), "/")
}

func placeholderKind(targetType string) string {
	switch targetType {
	case "static library", "shared library", "shared module":
		return placeholderLibrary
	case "executable":
		return placeholderProgram
	}
	return ""
}

// add provides a file or directory. It is a placeholder if it has a kind, or
// doesn't exist yet.
func (b *bundler) add(source, path, kind string) error {
	destination := filepath.Join(b.dir, path)
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	if !filepath.IsAbs(source) {
		// Meson only has the names of symbolic links, not what these refer to.
		b.result.Unknown = append(b.result.Unknown, path)
		return nil
	}
	info, err := os.Stat(source)
	if kind == "" && errors.Is(err, fs.ErrNotExist) {
		kind = placeholderFile
	}
	if kind != "" {
		b.result.Placeholders[path] = kind
		return os.WriteFile(destination, nil, 0o644)
	}
	if err != nil {
		return err
	}
	if info.IsDir() {
		return copyTree(source, destination)
	}
	return copyFile(source, destination, info.Mode())
}

// addLinks adds the names under which a shared library can be found. Each one
// refers to the previous: the first is the file itself.
func (b *bundler) addLinks(t Target) error {
	if len(t.Filename) != 1 || !strings.HasPrefix(t.Type, "shared ") {
		return nil
	}
	for i := 1; i < len(t.InstallFilename); i++ {
		link := filepath.Join(b.dir, installPath(t.InstallFilename[i]))
		if err := os.Symlink(filepath.Base(t.InstallFilename[i-1]), link); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	return nil
}

// addNeeded records which of the project's own libraries a shared library uses.
func (b *bundler) addNeeded(t Target, buildDir string, installed map[string]string) {
	if len(t.Filename) != 1 || !strings.HasPrefix(t.Type, "shared ") || installed[t.Filename[0]] == "" {
		return
	}
	path := installed[t.Filename[0]]
	for _, s := range t.TargetSources {
		for _, parameter := range s.Parameters {
			if !s.IsLinker() || strings.HasPrefix(parameter, "-") || !strings.Contains(parameter, ".so") {
				continue
			}
			if !filepath.IsAbs(parameter) {
				parameter = filepath.Join(buildDir, parameter)
			}
			if other := installed[parameter]; other != "" && other != path && !slices.Contains(b.result.Needed[path], other) {
				b.result.Needed[path] = append(b.result.Needed[path], other)
			}
		}
	}
}

func copyTree(source, destination string) error {
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(destination, relative)
		info, err := os.Stat(path)
		switch {
		case err != nil:
			// A link to a file that doesn't exist.
			return nil
		case info.IsDir():
			return os.MkdirAll(target, 0o755)
		default:
			return copyFile(path, target, info.Mode())
		}
	})
}

func copyFile(source, destination string, mode fs.FileMode) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(destination, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode.Perm()|0o200)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
