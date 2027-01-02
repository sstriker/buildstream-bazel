package units

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
)

// Index is what units.json has.
type Index struct {
	// Root is where the element has its sources.
	Root string `json:"root"`
	// Files tells where those are from that recipes refer to, by their path in the sandbox.
	Files map[string]File `json:"files"`
	// Headers has the lists that recipes refer to.
	Headers map[string][]string `json:"headers"`
	// Installed has the files of the interface that are placeholders.
	Installed map[string]Installed `json:"installed"`
}

// File has one of these.
type File struct {
	// Source is a path in the sources of the element.
	Source string `json:"source,omitempty"`
	// Generated is a path in the directory of the same name.
	Generated string `json:"generated,omitempty"`
	// Contents is the name of a file in the directory of the same name.
	Contents string `json:"contents,omitempty"`
	// Element has the file, at the given path.
	Element string `json:"element,omitempty"`
	Path    string `json:"path,omitempty"`
}

// Installed is what an installed file consists of.
type Installed struct {
	// Source is a path in the sources of the element, if it is a copy of that.
	Source string `json:"source,omitempty"`
	// Input is what has been compiled or linked otherwise.
	Input *Input `json:"input,omitempty"`
	// Outline is whether the names of sections and symbols suffice.
	Outline bool `json:"outline,omitempty"`
	// Strip has the options of strip for that.
	Strip []string `json:"strip,omitempty"`
	// Runpath is nil if commands didn't change that.
	Runpath *Runpath `json:"runpath,omitempty"`
}

// Normalize leaves out what differs each time that something else does the same.
func Normalize(r *Recipe) {
	r.Environment = slices.DeleteFunc(r.Environment, func(v string) bool {
		variable, _, _ := strings.Cut(v, "=")
		if r.Crate != nil {
			return ofBuild[variable] || strings.HasPrefix(variable, "COLLECT_")
		}
		return !variables[variable]
	})
	slices.Sort(r.Environment)
	rename := renamer()
	for i, a := range r.Args {
		r.Args[i] = rename(a)
	}
	for _, i := range slices.Sorted(maps.Keys(r.Inputs)) {
		r.Inputs[i].Path = rename(r.Inputs[i].Path)
	}
}

// variables are those that affect what the compiler and linker do. Others of a build, such
// as those of make, would only cause recipes to differ. That goes for the language of messages as
// well: make can get to a target in several ways, of which some set that.
var variables = map[string]bool{
	"C_INCLUDE_PATH": true, "COLLECT_GCC": true, "COLLECT_GCC_OPTIONS": true, "COMPILER_PATH": true, "CPATH": true, "CPLUS_INCLUDE_PATH": true, "GCC_EXEC_PREFIX": true,
	"LD_LIBRARY_PATH": true, "LD_RUN_PATH": true, "LIBRARY_PATH": true, "OBJC_INCLUDE_PATH": true, "PATH": true, "SOURCE_DATE_EPOCH": true,
}

// ofBuild are the ones to leave out for crates, of which code can use any variable.
var ofBuild = map[string]bool{
	"_": true, "CARGO_MAKEFLAGS": true, "COMPILER_PATH": true, "DESTDIR": true, "LD_DEBUG": true, "LD_DEBUG_OUTPUT": true, "LD_PRELOAD": true, "MAKEFLAGS": true, "MAKELEVEL": true, "MAKEOVERRIDES": true,
	"MAKE_TERMERR": true, "MAKE_TERMOUT": true, "MFLAGS": true, "NINJA_STATUS": true, "OLDPWD": true, "PWD": true, "RUSTC_WORKSPACE_WRAPPER": true, "RUSTC_WRAPPER": true, "SHLVL": true,
}

// temporary matches the start of names that the compiler driver chooses at random.
var temporary = regexp.MustCompile(`/tmp/cc[A-Za-z0-9]{6}`)

// temporaryPrefix is what these get instead, followed by a number.
const temporaryPrefix = "/tmp/cc"

// Writer writes units. Load returns a recipe that a placeholder refers to, and Locate where
// a file is from, given its path in the sandbox. Replaced has other contents for files that
// options of the linker refer to, or nil if these are missing. Known has the identifiers of
// recipes that something else already created the output of, by the ones in placeholders.
type Writer struct {
	Directory string
	State     string
	Locate    func(name string) (File, error)
	Index     Index
	Replaced  map[string][]byte
	Known     map[string]string
	ids       map[string]string
	compiled  map[string]string
}

// NewWriter creates the directory. State is the one in which compiler-stand-in stored
// recipes and contents.
func NewWriter(directory, state, root string, locate func(name string) (File, error)) (*Writer, error) {
	return &Writer{
		Directory: directory, State: state, Locate: locate, ids: map[string]string{}, compiled: map[string]string{},
		Index: Index{Root: root, Files: map[string]File{}, Headers: map[string][]string{}, Installed: map[string]Installed{}},
	}, os.MkdirAll(directory, 0o755)
}

// Close writes the index.
func (w *Writer) Close() error {
	data, err := json.MarshalIndent(w.Index, "", "\t")
	if err != nil {
		return err
	}
	return os.WriteFile(w.Directory+"/units.json", data, 0o644)
}

// Compiled returns the identifiers of recipes that compile a file, by the ones in placeholders.
func (w *Writer) Compiled() map[string]string {
	return w.compiled
}

// AddProgram adds the output of a recipe, or an outline of that, as if it got installed. It
// returns its identifier.
func (w *Writer) AddProgram(directory, recipe string, outline bool) (string, error) {
	id, err := w.addRecipe(recipe)
	if err == nil {
		w.Index.Installed[directory+"/"+id] = Installed{Input: &Input{Path: id, Recipes: []string{id}}, Outline: outline}
	}
	return id, err
}

// AddInstalled adds a file that got installed, given its contents.
func (w *Writer) AddInstalled(name string, data []byte) error {
	input, err := Describe(path.Base(name), data, w.StoreContents)
	if err != nil {
		return err
	}
	placeholder := data
	if IsArchive(data) {
		members, err := ArchiveMembers(name, data)
		if err != nil {
			return err
		}
		// It could be the placeholder of a crate.
		i := 0
		if input.Archive {
			i = slices.IndexFunc(input.Members, func(m *Input) bool { return len(m.Recipes) > 0 })
		}
		if i < 0 {
			return fmt.Errorf("%s has no placeholders", name)
		}
		placeholder = members[i].Data
	}
	options, err := StripOptions(placeholder)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	runpath, err := w.changedRunpath(input, data)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if input, err = w.addInput(input); err != nil {
		return err
	}
	w.Index.Installed[name] = Installed{Input: input, Strip: options, Runpath: runpath}
	return nil
}

// changedRunpath returns what commands did to a program or library after these linked it.
func (w *Writer) changedRunpath(input *Input, data []byte) (*Runpath, error) {
	if input.Archive || len(input.Recipes) != 1 {
		return nil, nil
	}
	r, err := w.load(input.Recipes[0])
	if err != nil || r.Linker == "" {
		return nil, err
	}
	return changedRunpath(data, r.Runpath)
}

// StoreContents writes the contents of a file.
func (w *Writer) StoreContents(digest string, data []byte) error {
	if err := os.MkdirAll(w.Directory+"/contents", 0o755); err != nil {
		return err
	}
	return os.WriteFile(w.Directory+"/contents/"+digest, data, 0o644)
}

// addInput returns the same with other identifiers.
func (w *Writer) addInput(input *Input) (*Input, error) {
	result := *input
	if input.IsExternal() {
		return &result, w.addFile(input.Path)
	}
	if input.Contents != "" {
		return &result, w.copyContents(input.Contents)
	}
	result.Recipes, result.Members = nil, nil
	for _, name := range input.Recipes {
		id, err := w.addRecipe(name)
		if err != nil {
			return nil, err
		}
		result.Recipes = append(result.Recipes, id)
	}
	for _, member := range input.Members {
		added, err := w.addInput(member)
		if err != nil {
			return nil, err
		}
		result.Members = append(result.Members, added)
	}
	return &result, nil
}

func (w *Writer) copyContents(digest string) error {
	if artifact.Exists(w.Directory + "/contents/" + digest) {
		return nil
	}
	return files.CopyContents(w.State+"/contents/"+digest, w.Directory+"/contents/"+digest)
}

func (w *Writer) addFile(name string) error {
	if _, known := w.Index.Files[name]; known {
		return nil
	}
	file, err := w.Locate(name)
	w.Index.Files[name] = file
	return err
}

// load returns a recipe that a placeholder refers to.
func (w *Writer) load(name string) (*Recipe, error) {
	data, err := os.ReadFile(w.State + "/recipes/" + name)
	if err != nil {
		return nil, err
	}
	var r Recipe
	return &r, json.Unmarshal(data, &r)
}

// addRecipe writes a recipe that a placeholder refers to, and all that this one does.
func (w *Writer) addRecipe(name string) (string, error) {
	if id := cmp.Or(w.Known[name], w.ids[name]); id != "" {
		return id, nil
	}
	return w.addUnknown(name)
}

// addUnknown writes a recipe, even if an earlier conversion did.
func (w *Writer) addUnknown(name string) (string, error) {
	stored, err := w.load(name)
	if err != nil {
		return "", err
	}
	r := *stored
	Normalize(&r)
	if r.Source != "" {
		if err := w.addFile(r.Source); err != nil {
			return "", err
		}
	}
	if r.Headers == "" {
		if r.Headers, err = w.includedBy(name); err != nil {
			return "", err
		}
	}
	if err := w.addHeaders(r.Headers); err != nil {
		return "", err
	}
	for _, i := range slices.Sorted(maps.Keys(r.Inputs)) {
		if r.Inputs[i], err = w.addInput(r.Inputs[i]); err != nil {
			return "", err
		}
	}
	for name, input := range r.Programs {
		if r.Programs[name], err = w.addInput(input); err != nil {
			return "", err
		}
	}
	for i, module := range r.Modules {
		// Each that imports a module compiles it, so this needs the files of that as well.
		if r.Modules[i] = w.ids[module]; r.Modules[i] == "" {
			if r.Modules[i], err = w.addUnknown(module); err != nil {
				return "", err
			}
		}
	}
	if err := w.addOthers(&r); err != nil {
		return "", err
	}
	id, err := w.write(&r)
	w.ids[name] = id
	if r.Compiler != "" {
		w.compiled[name] = id
	}
	return id, err
}

// addOthers adds the files that options of the linker refer to.
func (w *Writer) addOthers(r *Recipe) error {
	for name, digest := range r.Files {
		full := name
		if !path.IsAbs(name) {
			full = path.Join(r.Directory, name)
		}
		contents, isReplaced := w.Replaced[full]
		var err error
		switch {
		case !isReplaced:
			err = w.copyContents(digest)
		case contents == nil:
			err = fmt.Errorf("can't tell which symbols %s should have", name)
		default:
			r.Files[name] = Digest(contents)
			err = w.StoreContents(r.Files[name], contents)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (w *Writer) write(r *Recipe) (string, error) {
	data, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	id := Digest(data)
	if err := os.MkdirAll(w.Directory+"/recipes", 0o755); err != nil {
		return "", err
	}
	return id, os.WriteFile(w.Directory+"/recipes/"+id+".json", data, 0o644)
}

func (w *Writer) addHeaders(digest string) error {
	if _, known := w.Index.Headers[digest]; known || digest == "" {
		return nil
	}
	data, err := os.ReadFile(w.State + "/headers/" + digest)
	if err != nil {
		return err
	}
	names := []string{}
	for name := range strings.SplitSeq(string(data), "\n") {
		if name == "" {
			continue
		}
		names = append(names, name)
		if strings.HasSuffix(name, "/") {
			continue
		}
		if err := w.addFile(name); err != nil {
			return err
		}
	}
	w.Index.Headers[digest] = names
	return nil
}

// Included is the directory of the state that has which headers each recipe may include, as
// digests of lists. These aren't part of the recipe, as that has to be the same in each dry run:
// a parallel build may write a header while it already compiles files that could include
// it. There are several if a build compiles something again.
const Included = "included"

// includedBy returns the digest of the list of headers of a recipe, or nothing if there is none.
func (w *Writer) includedBy(name string) (string, error) {
	lines := func(file string) ([]string, error) {
		data, err := os.ReadFile(w.State + "/" + file)
		return strings.FieldsFunc(string(data), func(r rune) bool { return r == '\n' }), err
	}
	digests, err := lines(Included + "/" + name)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	if slices.Sort(digests); len(slices.Compact(digests)) == 1 {
		return digests[0], nil
	}
	var all []string
	for _, digest := range digests {
		names, err := lines("headers/" + digest)
		if err != nil {
			return "", err
		}
		all = append(all, names...)
	}
	slices.Sort(all)
	data := []byte(strings.Join(slices.Compact(all), "\n"))
	digest := Digest(data)
	return digest, os.WriteFile(w.State+"/headers/"+digest, data, 0o644)
}

// renamer returns a function that numbers temporary files, in the order in which it gets
// their names.
func renamer() func(string) string {
	numbers := map[string]string{}
	return func(text string) string {
		return temporary.ReplaceAllStringFunc(text, func(name string) string {
			if numbers[name] == "" {
				numbers[name] = fmt.Sprintf("%s%06d", temporaryPrefix, len(numbers))
			}
			return numbers[name]
		})
	}
}

// LoadIndex reads the index of a directory with units.
func LoadIndex(directory string) (*Index, error) {
	data, err := os.ReadFile(directory + "/units.json")
	if err != nil {
		return nil, err
	}
	result := &Index{}
	return result, json.Unmarshal(data, result)
}

// LoadRecipes reads the ones of a directory with units, by their identifier.
func LoadRecipes(directory string) (map[string]*Recipe, error) {
	return ReadRecipes(directory + "/recipes")
}

// ReadRecipes reads the ones in a directory, if there are any.
func ReadRecipes(directory string) (map[string]*Recipe, error) {
	names, err := filepath.Glob(directory + "/*.json")
	if err != nil {
		return nil, err
	}
	result := map[string]*Recipe{}
	for _, name := range names {
		data, err := os.ReadFile(name)
		if err != nil {
			return nil, err
		}
		r := &Recipe{}
		if err := json.Unmarshal(data, r); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		result[strings.TrimSuffix(path.Base(name), ".json")] = r
	}
	return result, nil
}

// LinkPrefix is what the line before the arguments of each failed link starts with. The
// directory that the linker has as its sysroot follows.
const LinkPrefix = "sysroot "
