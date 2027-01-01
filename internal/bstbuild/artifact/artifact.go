package artifact

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/parallel"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// Artifact is what an element installs, or its interface, that has placeholders
// for what needs to be built.
type Artifact struct {
	Path        string
	Directories []string
	Links       map[string]string
	Public      map[string]any
	// Interface is what the interface of the element has in addition, if this
	// is one, or if it is known.
	Interface *Interface
	// Built tells whether the files are there regardless.
	Built bool
}

// Marker is what files start with that some programs get instead of their contents.
// What follows tells which file it is, so that build-tracer can tell which are used.
const Marker = "narrow-sources left out the contents of "

// Interface describes the placeholders in the interface of an element.
type Interface struct {
	// Placeholders has the kinds of these files.
	Placeholders map[string]string
	// Uses has the elements with libraries that those of this one need.
	Uses []string
	// Targets has the labels of what builds these files, as far as that is known.
	Targets map[string]string
}

type treeFile struct {
	Directories []string          `json:"directories"`
	Links       map[string]string `json:"links"`
}

// Load reads an artifact or interface.
func Load(directory string) (*Artifact, error) {
	directory, err := filepath.Abs(directory)
	if err != nil {
		return nil, err
	}
	result := &Artifact{Path: directory, Links: map[string]string{}, Built: true}
	var tree treeFile
	if err := pyjson.ReadFile(directory+"/tree.json", &tree); err != nil {
		return nil, err
	}
	for _, name := range tree.Directories {
		result.Directories = append(result.Directories, pyjson.Decode(name))
	}
	for name, target := range tree.Links {
		result.Links[pyjson.Decode(name)] = pyjson.Decode(target)
	}
	if err := pyjson.ReadFile(directory+"/public.json", &result.Public); err != nil {
		return nil, err
	}
	if Exists(directory + "/placeholders.json") {
		result.Built = false
		result.Interface, err = LoadInterface(directory)
	}
	return result, err
}

// LoadAll reads those that arguments of the form <name>=<path> refer to.
func LoadAll(arguments []string) (map[string]*Artifact, error) {
	result := map[string]*Artifact{}
	for _, argument := range arguments {
		name, directory, ok := strings.Cut(argument, "=")
		if !ok {
			return nil, fmt.Errorf("%s has no path", argument)
		}
		a, err := Load(directory)
		if err != nil {
			return nil, err
		}
		result[name] = a
	}
	return result, nil
}

// LoadInterface reads what only interfaces have.
func LoadInterface(directory string) (*Interface, error) {
	var placeholders map[string]string
	if err := pyjson.ReadFile(directory+"/placeholders.json", &placeholders); err != nil {
		return nil, err
	}
	result := &Interface{Placeholders: map[string]string{}}
	for name, kind := range placeholders {
		result.Placeholders[pyjson.Decode(name)] = kind
	}
	if Exists(directory + "/targets.json") {
		if err := pyjson.ReadFile(directory+"/targets.json", &result.Targets); err != nil {
			return nil, err
		}
	}
	return result, pyjson.ReadFile(directory+"/uses.json", &result.Uses)
}

// SharedSuffix is what labels of targets for shared libraries end with.
const SharedSuffix = "_shared"

// Resolve follows links to other files of the artifact.
func (a *Artifact) Resolve(name string) string {
	for range maximumLinks {
		target, ok := a.Links[name]
		if !ok {
			break
		}
		if !strings.HasPrefix(target, "/") {
			target = "/" + filepath.Dir(name) + "/" + target
		}
		name = strings.TrimLeft(filepath.Clean(target), "/")
	}
	return name
}

// Files returns the paths of the regular files.
func (a *Artifact) Files() ([]string, error) {
	root := a.Path + "/files"
	if !Exists(root) {
		return nil, nil
	}
	var result []string
	err := Walk(root, func(name string, entry fs.DirEntry) error {
		if !entry.IsDir() {
			result = append(result, name)
		}
		return nil
	})
	return result, err
}

// Stage creates hard links to the files in a tree, or copies. If a function is given, it
// tells which paths are to be there.
func (a *Artifact) Stage(tree *Tree, location string, selected func(string) bool) error {
	if selected == nil {
		selected = func(string) bool { return true }
	}
	prefix := strings.Trim(location, "/")
	if prefix != "" {
		prefix += "/"
	}
	for _, name := range a.Directories {
		if selected(name) {
			if _, err := tree.Directory(prefix + name); err != nil {
				return err
			}
		}
	}
	files, err := a.Files()
	if err != nil {
		return err
	}
	// Names can differ by only which symlink of the tree they go through.
	sources := map[string]string{}
	for _, name := range files {
		if err := place(tree, prefix, name, selected, func(full string) error {
			sources[full] = a.Path + "/files/" + name
			return nil
		}); err != nil {
			return err
		}
	}
	p := parallel.New()
	for full, source := range sources {
		if err := p.Run(func() error { return link(source, full) }); err != nil {
			break
		}
	}
	if err := p.Wait(nil); err != nil {
		return err
	}
	for _, name := range SortedKeys(a.Links) {
		if err := place(tree, prefix, name, selected, func(full string) error {
			return os.Symlink(a.Links[name], full)
		}); err != nil {
			return err
		}
	}
	return nil
}

// link copies the file instead if the tree is on another file system.
func link(source, target string) error {
	err := os.Link(source, target)
	if !errors.Is(err, syscall.EXDEV) {
		return err
	}
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	from, err := os.Open(source)
	if err != nil {
		return err
	}
	defer from.Close()
	to, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = io.Copy(to, from)
	return errors.Join(err, to.Chmod(info.Mode()), to.Close(), os.Chtimes(target, info.ModTime(), info.ModTime()))
}

func place(tree *Tree, prefix, name string, selected func(string) bool, create func(string) error) error {
	if !selected(name) {
		return nil
	}
	full, err := tree.Replace(prefix + name)
	if err != nil || full == "" {
		return err
	}
	return create(full)
}

// SortedKeys returns the keys of a map in order.
func SortedKeys[V any](m map[string]V) []string {
	result := make([]string, 0, len(m))
	for key := range m {
		result = append(result, key)
	}
	sort.Strings(result)
	return result
}

// Strings returns the values of a list that got decoded from JSON.
func Strings(value any) []string {
	list, _ := value.([]any)
	result := make([]string, 0, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok {
			result = append(result, s)
		}
	}
	return result
}

// IntegrationCommands returns what to run once the artifact is in a sandbox.
func (a *Artifact) IntegrationCommands() []string {
	return Strings(a.Public["integration-commands"])
}

// Environment returns the environment of those commands.
func (a *Artifact) Environment() map[string]string {
	return Environment(a.Public)
}

// Environment returns the environment that public data of an element has.
func Environment(public map[string]any) map[string]string {
	result := map[string]string{}
	variables, _ := public["environment"].(map[string]any)
	for name, value := range variables {
		result[name], _ = value.(string)
	}
	return result
}

// Filter returns which paths belong to the given split domains.
func (a *Artifact) Filter(include, exclude []string, orphans bool) (func(string) bool, error) {
	splits, _ := a.Public["split-rules"].(map[string]any)
	rules := map[string]*regexp.Regexp{}
	for domain, globs := range splits {
		alternatives := []string{}
		for _, glob := range Strings(globs) {
			alternatives = append(alternatives, GlobToRegexp(glob))
		}
		if len(alternatives) == 0 {
			continue
		}
		rule, err := regexp.Compile(`\A(?:` + strings.Join(alternatives, "|") + `)\z`)
		if err != nil {
			return nil, err
		}
		rules[domain] = rule
	}
	return func(name string) bool {
		included, any := false, false
		for domain, rule := range rules {
			if !rule.MatchString("/" + name) {
				continue
			}
			if slices.Contains(exclude, domain) {
				return false
			}
			any = true
			// BuildStream considers all domains if none are listed.
			included = included || len(include) == 0 || slices.Contains(include, domain)
		}
		return included || orphans && !any
	}, nil
}

var globTokens = regexp.MustCompile(`(?s)\*\*/?|\*|\?|\[[^\]]+\]|.`)

// GlobToRegexp is equivalent to buildstream.utils._glob2re().
func GlobToRegexp(glob string) string {
	var result strings.Builder
	result.WriteString("(?:")
	for _, token := range globTokens.FindAllString(glob, -1) {
		switch {
		case strings.HasPrefix(token, "**"):
			result.WriteString(".*" + regexp.QuoteMeta(token[2:]))
		case token == "*":
			result.WriteString("[^/]*")
		case token == "?":
			result.WriteString("[^/]")
		case strings.HasPrefix(token, "[") && len(token) > 1:
			result.WriteString(strings.Replace(token, "[!", "[^", 1))
		default:
			result.WriteString(regexp.QuoteMeta(token))
		}
	}
	result.WriteString(")")
	return result.String()
}

// move renames a directory, or copies what it has if that is on another file system.
func move(from, to string) error {
	err := os.Rename(from, to)
	if !errors.Is(err, syscall.EXDEV) {
		return err
	}
	if err := os.Mkdir(to, 0o755); err != nil {
		return err
	}
	p := parallel.New()
	return p.Wait(Walk(from, func(name string, entry fs.DirEntry) error {
		switch {
		case entry.IsDir():
			return os.Mkdir(to+"/"+name, 0o755)
		case entry.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(from + "/" + name)
			return errors.Join(err, os.Symlink(target, to+"/"+name))
		}
		return p.Run(func() error { return link(from+"/"+name, to+"/"+name) })
	}))
}

// Collect moves a directory to an output directory, as an artifact.
func Collect(root, output string, public map[string]any) error {
	files := output + "/files"
	if err := move(root, files); err != nil {
		return err
	}
	directories, links := []string{}, map[string]string{}
	err := Walk(files, func(name string, entry fs.DirEntry) error {
		switch {
		case entry.IsDir():
			directories = append(directories, name)
		case entry.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(files + "/" + name)
			if err != nil {
				return err
			}
			links[name] = target
			return os.Remove(files + "/" + name)
		}
		return nil
	})
	if err != nil {
		return err
	}
	sort.Strings(directories)
	if err := pyjson.WriteFile(output+"/tree.json", map[string]any{"directories": directories, "links": links}); err != nil {
		return err
	}
	return pyjson.WriteFile(output+"/public.json", public)
}
