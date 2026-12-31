package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/converter/internal/cli"
	"github.com/sstriker/buildstream-bazel/converter/internal/fileapi"
	"github.com/sstriker/buildstream-bazel/converter/internal/ninja"
	"github.com/sstriker/buildstream-bazel/converter/ir"
)

// Kinds of files that need to be built.
const (
	placeholderLibrary = "library"
	placeholderProgram = "program"
	placeholderFile    = "file"
)

// placeholderMark is how a placeholder in the build directory starts. What
// follows is its path. That tells where it gets installed, whichever command of
// the install script does so.
const placeholderMark = "convert-element-cmake placeholder "

// installReport describes the directory of --out-install-dir. All paths are
// relative to it, unless stated otherwise.
type installReport struct {
	// Placeholders has the kind of each file that is empty, as it needs to be built.
	Placeholders map[string]string `json:"placeholders"`
	// Needed has the shared libraries of the project that each of these uses.
	Needed map[string][]string `json:"needed"`
	// Generated has the paths in the build directory of files that commands write.
	Generated map[string]string `json:"generated"`
}

// writeNotInstalled handles --out-not-installed.
func writeNotInstalled(name string, pkg *ir.Package) error {
	if name == "" {
		return nil
	}
	body, err := json.Marshal(notInstalled(pkg))
	if err != nil {
		return err
	}
	return os.WriteFile(name, body, 0o644)
}

func notInstalled(pkg *ir.Package) []string {
	result := []string{}
	installs := false
	for _, t := range pkg.Targets {
		if t.InstallDest != "" {
			installs = true
		} else if t.Kind == ir.KindCCBinary {
			result = append(result, "//"+strings.TrimPrefix(pkg.SubPackages[t.Name], ".")+":"+t.Name)
		}
	}
	if !installs {
		return []string{}
	}
	return result
}

// rpathChange matches commands that only work for actual programs.
var rpathChange = regexp.MustCompile(`(?s)file\(RPATH_(?:CHANGE|SET|REMOVE|CHECK)\s.*?"\)`)

// writeConfigureLog copies CMake's own log, also if it failed.
func writeConfigureLog(a cli.Args, buildDir string) error {
	if buildDir == "" || a.OutConfigureLog == "" {
		return nil
	}
	body, err := os.ReadFile(filepath.Join(buildDir, "CMakeFiles", "CMakeConfigureLog.yaml"))
	if errors.Is(err, fs.ErrNotExist) {
		// Not every project does checks.
		return nil
	}
	if err != nil {
		return err
	}
	return os.WriteFile(a.OutConfigureLog, body, 0o644)
}

// maybeWriteInstallDir handles --out-install-dir. The conversion is of use
// without it, so doesn't fail if the project can't be installed this way.
func maybeWriteInstallDir(ctx context.Context, a cli.Args, buildDir string, r *fileapi.Reply, g *ninja.Graph) {
	if a.OutInstallDir == "" || a.ReplyDir != "" {
		return
	}
	if err := writeInstallDir(ctx, a.OutInstallDir, a.OutInstallReport, buildDir, r, g); err != nil {
		fmt.Fprintf(os.Stderr, "convert-element-cmake: no --out-install-dir: %v\n", err)
	}
}

// writeInstallDir runs the project's install script without having built it.
// Files that would have been are empty. It alters the build directory, so
// nothing may use that afterwards.
func writeInstallDir(ctx context.Context, dir, reportPath, buildDir string, r *fileapi.Reply, g *ninja.Graph) error {
	links := libraryLinks(buildDir, g)
	kinds, err := createPlaceholders(buildDir, r, g, links)
	if err != nil {
		return err
	}
	if err := editInstallScripts(buildDir); err != nil {
		return err
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "cmake", "--install", buildDir)
	cmd.Env = append(os.Environ(), "DESTDIR="+dir)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return errors.Join(fmt.Errorf("cmake --install: %w", err), os.RemoveAll(dir))
	}
	report, err := collectPlaceholders(dir, kinds)
	if err != nil {
		return err
	}
	addNeededLibraries(report, links, buildDir, r)
	body, err := json.MarshalIndent(report.installReport, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(reportPath, append(body, '\n'), 0o644)
}

// buildLinks has what symbolic links in the build directory refer to, by path
// relative to that. These are the names of versioned libraries and programs.
type buildLinks map[string]string

func libraryLinks(buildDir string, g *ninja.Graph) buildLinks {
	links := buildLinks{}
	if g == nil {
		return links
	}
	for _, b := range g.Builds {
		if b.Rule != "CMAKE_SYMLINK_LIBRARY" && b.Rule != "CMAKE_SYMLINK_EXECUTABLE" || len(b.Inputs) == 0 {
			continue
		}
		// The first output is the name that programs load.
		target := relativeTo(buildDir, b.Inputs[0])
		for _, output := range slices.Concat(b.Outputs, b.ImplicitOuts) {
			if path := relativeTo(buildDir, output); path != "" && target != "" {
				links[path] = target
				target = path
			}
		}
	}
	return links
}

// files returns the files that a target's artifacts are.
func (links buildLinks) files(buildDir string, t fileapi.Target) (paths []string) {
	for _, artifact := range t.Artifacts {
		path := relativeTo(buildDir, artifact.Path)
		for links[path] != "" {
			path = links[path]
		}
		if path != "" {
			paths = append(paths, path)
		}
	}
	return paths
}

// createPlaceholders writes the files that a build would. It returns their
// kinds, by path relative to the build directory.
func createPlaceholders(buildDir string, r *fileapi.Reply, g *ninja.Graph, links buildLinks) (map[string]string, error) {
	kinds := map[string]string{}
	for _, t := range r.Targets {
		kind := placeholderLibrary
		if t.Type == "EXECUTABLE" {
			kind = placeholderProgram
		}
		for _, path := range links.files(buildDir, t) {
			kinds[path] = kind
		}
	}
	if g != nil {
		for _, b := range g.Builds {
			if b.Rule != "CUSTOM_COMMAND" {
				continue
			}
			for _, output := range slices.Concat(b.Outputs, b.ImplicitOuts) {
				if path := relativeTo(buildDir, output); path != "" && kinds[path] == "" {
					kinds[path] = placeholderFile
				}
			}
		}
	}
	for path, kind := range kinds {
		full := filepath.Join(buildDir, path)
		if _, err := os.Lstat(full); err == nil || strings.HasPrefix(path, "CMakeFiles/") {
			delete(kinds, path)
			continue
		}
		mode := os.FileMode(0o755)
		if kind == placeholderFile {
			mode = 0o644
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(full, []byte(placeholderMark+path), mode); err != nil {
			return nil, err
		}
	}
	for path, target := range links {
		full := filepath.Join(buildDir, path)
		if _, err := os.Lstat(full); err == nil {
			continue
		}
		if err := os.Symlink(filepath.Base(target), full); err != nil {
			return nil, err
		}
	}
	return kinds, nil
}

// relativeTo returns a path in a directory relative to it, given that or its
// absolute path. It is empty for others.
func relativeTo(dir, path string) string {
	if filepath.IsAbs(path) {
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return ""
		}
		path = rel
	}
	if !filepath.IsLocal(path) {
		return ""
	}
	return filepath.Clean(path)
}

func editInstallScripts(buildDir string) error {
	return filepath.WalkDir(buildDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.Name() != "cmake_install.cmake" {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(path, rpathChange.ReplaceAll(body, nil), 0o644)
	})
}

type installedPlaceholders struct {
	installReport
	// paths has where each file of the build directory gets installed.
	paths map[string][]string
}

func collectPlaceholders(dir string, kinds map[string]string) (*installedPlaceholders, error) {
	result := &installedPlaceholders{
		installReport: installReport{Placeholders: map[string]string{}, Needed: map[string][]string{}, Generated: map[string]string{}},
		paths:         map[string][]string{},
	}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		mark, ok := bytes.CutPrefix(body, []byte(placeholderMark))
		if !ok {
			return nil
		}
		source, installed := string(mark), relativeTo(dir, path)
		result.Placeholders[installed] = kinds[source]
		result.paths[source] = append(result.paths[source], installed)
		if kinds[source] == placeholderFile {
			result.Generated[installed] = source
		}
		return os.Truncate(path, 0)
	})
	return result, err
}

func addNeededLibraries(report *installedPlaceholders, links buildLinks, buildDir string, r *fileapi.Reply) {
	installed := func(t fileapi.Target) (paths []string) {
		for _, path := range links.files(buildDir, t) {
			paths = append(paths, report.paths[path]...)
		}
		return paths
	}
	for _, t := range r.Targets {
		if t.Type != "SHARED_LIBRARY" && t.Type != "MODULE_LIBRARY" {
			continue
		}
		var needed []string
		for _, dependency := range t.Dependencies {
			if other, ok := r.Targets[dependency.Id]; ok && other.Type == "SHARED_LIBRARY" {
				needed = append(needed, installed(other)...)
			}
		}
		slices.Sort(needed)
		if len(needed) > 0 {
			for _, path := range installed(t) {
				report.Needed[path] = slices.Compact(needed)
			}
		}
	}
}
