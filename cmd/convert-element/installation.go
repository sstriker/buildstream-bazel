package main

import (
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/binaries"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/patterns"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

var (
	debugSource   = regexp.MustCompile(`\A/?usr/(lib|src)/debug/`)
	perlHeader    = regexp.MustCompile(`\A/?usr/lib/.*\.h\z`)
	pkgConfigFile = regexp.MustCompile(`/pkgconfig/[^/]+\.pc\z`)
	otherLibrary  = regexp.MustCompile(`/(debug|gconv)/`)
)

func isHeader(name string) bool {
	// Debug information comes with copies of sources, including headers. Nothing
	// compiles against those, and there are too many to list them in a BUILD file.
	if debugSource.MatchString(name) {
		return false
	}
	// Perl installs headers for its extensions in another directory.
	return strings.Contains(name, "/include/") || perlHeader.MatchString(name)
}

// installation is what an element installs: an artifact, or an interface.
type installation struct {
	*artifact.Artifact
	files map[string]bool
	// These are only there for an interface. See internal/bstbuild/introspect.
	placeholders map[string]string
	generated    map[string]string
	needed       map[string][]string
	targets      map[string]string
}

func readInstallation(directory string) (*installation, error) {
	a, err := artifact.Load(directory)
	if err != nil {
		return nil, err
	}
	i := &installation{Artifact: a, files: map[string]bool{}}
	for name, value := range map[string]any{"placeholders": &i.placeholders, "generated": &i.generated, "needed": &i.needed, "targets": &i.targets} {
		if file := directory + "/" + name + ".json"; artifact.Exists(file) {
			if err := pyjson.ReadFile(file, value); err != nil {
				return nil, err
			}
		}
	}
	paths, err := a.Files()
	for _, name := range paths {
		i.files[name] = true
	}
	return i, err
}

// resolve follows symlinks, and returns an empty string if another element has the file.
func (i *installation) resolve(name string) string {
	const maximumLinks = 40
	for range maximumLinks {
		if i.files[name] {
			return name
		}
		link := name
		for link != "." && i.Links[link] == "" {
			link = path.Dir(link)
		}
		if link == "." {
			return ""
		}
		target := i.Links[link]
		if !path.IsAbs(target) {
			target = "/" + path.Dir(link) + "/" + target
		}
		name = strings.TrimPrefix(path.Clean(target+"/"+strings.TrimPrefix(name, link)), "/")
	}
	return ""
}

// paths returns those of files and symlinks.
func (i *installation) paths() []string {
	return append(artifact.SortedKeys(i.files), artifact.SortedKeys(i.Links)...)
}

// headers returns the paths of headers, with those of the actual files.
func (i *installation) headers() map[string]string {
	result := map[string]string{}
	for _, name := range i.paths() {
		if !isHeader(name) {
			continue
		}
		if resolved := i.resolve(name); resolved != "" && i.placeholders[resolved] == "" {
			result[name] = i.Path + "/files/" + resolved
		}
	}
	return result
}

// includeDirectories returns directories that pkg-config tells users of the element to search.
func (i *installation) includeDirectories() ([]string, error) {
	directories := map[string]bool{}
	for name := range i.headers() {
		for name != "." {
			name = path.Dir(name)
			directories[name] = true
		}
	}
	var result []string
	for _, name := range artifact.SortedKeys(i.files) {
		if !pkgConfigFile.MatchString(name) {
			continue
		}
		data, err := os.ReadFile(i.Path + "/files/" + name)
		if err != nil {
			return nil, err
		}
		for _, directory := range patterns.IncludeDirectories(string(data)) {
			if directory = strings.TrimLeft(directory, "/"); directories[directory] && !slices.Contains(result, directory) {
				result = append(result, directory)
			}
		}
	}
	return result, nil
}

// libraries maps the paths of libraries to those of the files that they refer to.
func (i *installation) libraries() map[string]string {
	result := map[string]string{}
	for _, name := range i.paths() {
		if bstbuild.LibraryName(name) != "" && !otherLibrary.MatchString(name) {
			if resolved := i.resolve(name); resolved != "" {
				result[name] = resolved
			}
		}
	}
	return result
}

// neededLibraries returns the paths of libraries of the element that a shared library uses.
func (i *installation) neededLibraries(library string) ([]string, error) {
	libraries := i.libraries()
	byName := map[string]string{}
	for _, name := range artifact.SortedKeys(libraries) {
		byName[path.Base(name)] = libraries[name]
	}
	direct := func(name string) ([]string, error) {
		if len(i.placeholders) > 0 {
			return i.needed[name], nil
		}
		data, err := os.ReadFile(i.Path + "/files/" + name)
		if err != nil {
			return nil, err
		}
		var result []string
		names, _ := binaries.Needed(data)
		for _, name := range names {
			if other := byName[name]; other != "" {
				result = append(result, other)
			}
		}
		return result, nil
	}
	result, queue := []string{}, []string{library}
	for len(queue) > 0 {
		last := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		others, err := direct(last)
		if err != nil {
			return nil, err
		}
		for _, other := range others {
			if other != library && !slices.Contains(result, other) {
				result, queue = append(result, other), append(queue, other)
			}
		}
	}
	return result, nil
}
