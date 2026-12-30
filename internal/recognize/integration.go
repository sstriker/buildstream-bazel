package recognize

import (
	"embed"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

// integrationFS holds the recognizers of programs that integration commands
// run. Those create an index of what several elements install, such as all
// schemas of GLib. They are apart from the ones for builds, as these programs
// find their input by themselves.
//
//go:embed integration/*.star
var integrationFS embed.FS

// Integration is a program that is about to run, for Integrate.
type Integration struct {
	// Driver is the name of the program, without its directory.
	Driver string
	Args   []string
	// Environment has the variables, like os.Environ().
	Environment []string
	// Contents returns what a file has. If that isn't known, it's empty.
	Contents func(path string) (string, error)
	// Glob returns the paths that match a pattern, like filepath.Glob().
	Glob func(pattern string) ([]string, error)
}

// Creates is what a program would write. Paths are as in its arguments.
type Creates struct {
	Files []string
	// Directories are those in which only the program knows the names of the
	// files. That's for what others can do without.
	Directories []string
	// Reads has patterns of all files that affect the output. Two asterisks
	// stand for any number of directories.
	Reads []string
	// Loads has patterns of those that are plugins, which need the libraries
	// that these link to.
	Loads []string
}

var (
	integrationToolsOnce sync.Once
	integrationTools     map[string]string
)

// IntegrationTools maps the names of the programs that Integrate knows to the
// file of the recognizer that does. That has to be its first line, as in
//
//	# Integrates: glib-compile-schemas
//
// This doesn't use sync.OnceValue, as each program that imports this package
// then has these recognizers. An edit of one would repeat what any of these do.
func IntegrationTools() map[string]string {
	integrationToolsOnce.Do(func() {
		integrationTools = map[string]string{}
		names, err := fs.Glob(integrationFS, "integration/*.star")
		if err != nil {
			panic(err)
		}
		for _, name := range names {
			src, err := integrationFS.ReadFile(name)
			if err != nil {
				panic(err)
			}
			first, _, _ := strings.Cut(string(src), "\n")
			list, ok := strings.CutPrefix(first, "# Integrates: ")
			if !ok {
				panic(name + " doesn't start with what it integrates")
			}
			for _, tool := range strings.Split(list, ", ") {
				integrationTools[tool] = name
			}
		}
	})
	return integrationTools
}

// Integrate returns what a program would create, or nil if there is no telling
// without running it. It asks the function integrate() of a recognizer. Like
// StandIn, it never guesses.
func Integrate(i Integration) (*Creates, error) {
	file, ok := IntegrationTools()[i.Driver]
	if !ok {
		return nil, nil
	}
	src, err := integrationFS.ReadFile(file)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSuffix(path.Base(file), ".star")
	thread := &starlark.Thread{Name: "integration:" + name}
	globals, err := starlark.ExecFileOptions(starlarkFileOptions, thread, file, src, starlark.StringDict{
		"creates": starlark.NewBuiltin("creates", starlarkCreates),
		"options": starlark.NewBuiltin("options", starlarkOptions),
	})
	if err != nil {
		return nil, fmt.Errorf("recognizer %q: %w", name, err)
	}
	function, ok := globals["integrate"].(starlark.Callable)
	if !ok {
		return nil, fmt.Errorf("recognizer %q has no function integrate", name)
	}
	v, err := starlark.Call(thread, function, starlark.Tuple{i.toStarlark()}, nil)
	if err != nil {
		return nil, fmt.Errorf("recognizer %q: integrate: %w", name, err)
	}
	if v == starlark.None {
		return nil, nil
	}
	st, ok := v.(*starlarkstruct.Struct)
	if !ok {
		return nil, fmt.Errorf("recognizer %q: integrate() must return creates(...) or None, got %s", name, v.Type())
	}
	c := &Creates{}
	for field, list := range map[string]*[]string{"files": &c.Files, "directories": &c.Directories, "reads": &c.Reads, "loads": &c.Loads} {
		if *list, err = goStringList(attrOrNone(st, field)); err != nil {
			return nil, fmt.Errorf("recognizer %q: %s: %w", name, field, err)
		}
	}
	if len(c.Files) == 0 && len(c.Directories) == 0 {
		return nil, fmt.Errorf("recognizer %q: integrate() returned no output", name)
	}
	return c, nil
}

func (i Integration) toStarlark() starlark.Value {
	environment := starlark.NewDict(len(i.Environment))
	for _, variable := range i.Environment {
		name, value, _ := strings.Cut(variable, "=")
		// Strings can always be a key.
		_ = environment.SetKey(starlark.String(name), starlark.String(value))
	}
	return starlarkstruct.FromStringDict(starlarkstruct.Default, starlark.StringDict{
		"driver":      starlark.String(i.Driver),
		"args":        stringsToStarlark(i.Args),
		"environment": environment,
		"contents": starlark.NewBuiltin("contents", func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var name string
			if err := starlark.UnpackArgs(b.Name(), args, kwargs, "path", &name); err != nil {
				return nil, err
			}
			body, err := i.Contents(name)
			if err != nil {
				return starlark.None, nil
			}
			return starlark.String(body), nil
		}),
		"glob": starlark.NewBuiltin("glob", func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var pattern string
			if err := starlark.UnpackArgs(b.Name(), args, kwargs, "pattern", &pattern); err != nil {
				return nil, err
			}
			paths, err := i.Glob(pattern)
			if err != nil {
				return nil, err
			}
			return stringsToStarlark(paths), nil
		}),
	})
}

// starlarkCreates is the builtin that integrate() returns the result of.
func starlarkCreates(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var files, directories, reads, loads starlark.Value = starlark.None, starlark.None, starlark.None, starlark.None
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "files?", &files, "directories?", &directories, "reads?", &reads, "loads?", &loads); err != nil {
		return nil, err
	}
	return starlarkstruct.FromStringDict(starlarkstruct.Default, starlark.StringDict{
		"files": files, "directories": directories, "reads": reads, "loads": loads,
	}), nil
}

// Absolute returns the same with all paths relative to a directory resolved,
// without duplicates.
func (c *Creates) Absolute(directory string) *Creates {
	resolve := func(paths []string) []string {
		result := []string{}
		for _, p := range paths {
			if !filepath.IsAbs(p) {
				p = filepath.Join(directory, p)
			}
			result = append(result, filepath.Clean(p))
		}
		slices.Sort(result)
		return slices.Compact(result)
	}
	return &Creates{Files: resolve(c.Files), Directories: resolve(c.Directories), Reads: resolve(c.Reads), Loads: resolve(c.Loads)}
}
