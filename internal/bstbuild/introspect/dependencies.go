package introspect

import (
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/patterns"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

var (
	// Headers matches the paths of installed ones.
	Headers = patterns.Full(`/usr/(?:lib/.*/)?include/.*|/usr/lib/.*\.h`)

	// NotLinked matches those of libraries that aren't for programs to link to.
	NotLinked      = regexp.MustCompile(`/(?:debug|gconv)/`)
	module         = regexp.MustCompile(`/pkgconfig/([^/]+)\.pc\z`)
	includingFiles = patterns.Full(`.*\.(?:[chS]|cc|cpp|cxx|c\+\+|C|H|hh|hpp|hxx|h\+\+|inc|inl|ipp|tcc|in|cmake|m|mm)`)
)

type set = map[string]bool

// Dependencies is what the elements in the sandbox provide.
type Dependencies struct {
	stage        *artifact.Tree
	repositories map[string]string
	// These are by element, except for headers, which has the element of each path.
	libraries     map[string]map[string][]string
	shared        map[string]set
	headers       map[string]string
	roots         map[string]set
	modules       map[string]set
	distributions map[string]set
}

// FindDependencies returns those that targets can refer to.
func FindDependencies(b *bstbuild.Build, options *Options) (*Dependencies, error) {
	d := &Dependencies{
		stage: b.Stage, repositories: options.Repositories, headers: map[string]string{},
		libraries: map[string]map[string][]string{}, shared: map[string]set{}, roots: map[string]set{}, modules: map[string]set{}, distributions: map[string]set{},
	}
	for _, location := range b.Element.Layout {
		for _, name := range location.Elements {
			if d.repositories[name] == "" {
				continue
			}
			a := b.Artifacts[name]
			targets := map[string]string{}
			if a.Interface != nil {
				targets = a.Interface.Targets
			} else if file := options.Targets[name]; file != "" {
				if err := pyjson.ReadFile(file, &targets); err != nil {
					return nil, err
				}
			}
			if err := d.add(name, strings.TrimRight(location.Directory, "/")+"/", a, targets); err != nil {
				return nil, err
			}
		}
	}
	return d, nil
}

func addTo(sets map[string]set, name, value string) {
	if sets[name] == nil {
		sets[name] = set{}
	}
	sets[name][value] = true
}

func (d *Dependencies) add(name, prefix string, a *artifact.Artifact, targets map[string]string) error {
	paths, err := a.Files()
	if err != nil {
		return err
	}
	for _, file := range append(paths, artifact.SortedKeys(a.Links)...) {
		library := bstbuild.LibraryName(file)
		if library != "" && !NotLinked.MatchString(file) {
			if d.libraries[name] == nil {
				d.libraries[name] = map[string][]string{}
			}
			d.libraries[name][library] = append(d.libraries[name][library], prefix+file)
			if strings.HasSuffix(targets[a.Resolve(file)], artifact.SharedSuffix) {
				addTo(d.shared, name, library)
			}
		} else if Headers.MatchString("/" + file) {
			d.headers[prefix+file] = name
		}
		if match := patterns.Distribution.FindStringSubmatch(file); isDistribution(match) {
			addTo(d.distributions, name, patterns.DistributionTarget(match[2]))
		}
		// Links may refer to files of other elements, which provide these.
		if match := module.FindStringSubmatch(file); match != nil {
			if err := d.addModule(name, match[1], prefix+file); err != nil {
				return err
			}
		}
	}
	return nil
}

// isDistribution returns whether a match is of what tells the name of a Python package,
// as opposed to another file that is next to it.
func isDistribution(match []string) bool {
	return match != nil && (match[3] == "" || match[3] == "/METADATA" || match[3] == "/PKG-INFO")
}

func (d *Dependencies) addModule(name, module, file string) error {
	addTo(d.modules, name, module)
	full, err := d.stage.Locate(file)
	if err != nil || !artifact.IsFile(full) {
		return err
	}
	contents, err := os.ReadFile(full)
	if err != nil {
		return err
	}
	for _, directory := range patterns.IncludeDirectories(string(contents)) {
		if directory != "/usr/include" {
			addTo(d.roots, name, directory)
		}
	}
	return nil
}

// Manifest returns the imports manifest for converters.
func (d *Dependencies) Manifest() map[string]any {
	names := set{}
	for name := range d.libraries {
		names[name] = true
	}
	maps.Copy(names, keys(d.modules))
	maps.Copy(names, keys(d.distributions))
	elements := []any{}
	for _, name := range artifact.SortedKeys(names) {
		repository := d.repositories[name]
		label := func(target string) string { return "@" + repository + "//:" + target }
		exports := []any{}
		for _, library := range artifact.SortedKeys(d.libraries[name]) {
			export := map[string]any{
				"bazel_label":    label("library_" + library),
				"shared_label":   label("shared_" + library),
				"cmake_target":   repository + "::" + library,
				"link_libraries": []string{library},
				"link_paths":     slices.Sorted(slices.Values(d.libraries[name][library])),
			}
			if !d.shared[name][library] {
				export["linked_statically"] = true
			}
			exports = append(exports, export)
		}
		for _, distribution := range artifact.SortedKeys(d.distributions[name]) {
			exports = append(exports, map[string]any{
				"bazel_label":  label(distribution),
				"cmake_target": strings.TrimPrefix(distribution, "python_"),
			})
		}
		elements = append(elements, map[string]any{
			"name":                   repository,
			"umbrella_label":         label("installed_headers"),
			"umbrella_include_roots": artifact.SortedKeys(d.roots[name]),
			"pkg_config":             artifact.SortedKeys(d.modules[name]),
			"exports":                exports,
		})
	}
	return map[string]any{"version": 1, "elements": elements}
}

func keys(sets map[string]set) set {
	result := set{}
	for name := range sets {
		result[name] = true
	}
	return result
}

// includes returns what a file with code includes, if there is one.
func includes(name string) ([]string, error) {
	if !artifact.IsFile(name) {
		return nil, nil
	}
	contents, err := os.ReadFile(name)
	return patterns.Includes(contents), err
}

// inclusion is what a file in some directory includes. The directory is empty for
// that of sources, as the converter knows about these.
type inclusion struct {
	directory, name string
}

// Used returns the elements with headers that code includes, also by way of other headers.
//
// The converter provides the ones in directories that commands list. This is
// about those that compilers find by themselves.
func (d *Dependencies) Used(root string) ([]string, error) {
	var queue []inclusion
	seen, result := set{}, set{}
	follow := func(directory, file string) error {
		names, err := includes(file)
		for _, name := range names {
			queue = append(queue, inclusion{directory, name})
		}
		return err
	}
	if err := files.Visit(root, func(name string, _ fs.DirEntry) error {
		if !includingFiles.MatchString(filepath.Base(name)) {
			return nil
		}
		return follow("", root+"/"+name)
	}); err != nil {
		return nil, err
	}
	for len(queue) > 0 {
		next := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		for _, parent := range []string{"/usr/include", "/usr/include/x86_64-linux-gnu", next.directory} {
			file := path.Join(parent, next.name)
			element := d.headers[file]
			if parent == "" || element == "" || seen[file] {
				continue
			}
			seen[file], result[element] = true, true
			full, err := d.stage.Locate(file)
			if err != nil {
				return nil, err
			}
			if err := follow(path.Dir(file), full); err != nil {
				return nil, err
			}
		}
	}
	return artifact.SortedKeys(result), nil
}
