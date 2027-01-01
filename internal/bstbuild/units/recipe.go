// Package units has what it takes to compile and link each file of an element separately.
//
// A dry run finds out how: compiler-stand-in writes a recipe for each file that a build
// would compile or link, and a placeholder that refers to it. The package dryrun turns those
// that what gets installed consists of into units, which don't differ if the same is
// done in another way, such as by another process:
//
//	recipes/<id>.json  a [Recipe]. The identifier is that of its contents
//	contents/<digest>  other files that get linked
//	generated/<path>   sources and headers that aren't in the sources of the element
//	units.json         an [Index]: where the files that recipes refer to come from, and what
//	                   installed files consist of
//
// The package unitbuild creates the artifact of the element from those.
package units

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"path"
	"regexp"
	"slices"
)

// Recipe tells how to create what a placeholder is for.
type Recipe struct {
	// Driver is the path of the compiler driver.
	Driver string `json:"driver"`
	// Compiler is the path of the program that compiles, if it is an object.
	Compiler string `json:"compiler,omitempty"`
	// Machine has options of the driver that the assembler needs as well.
	Machine []string `json:"machine,omitempty"`
	// Linker is the path of the one that links, if it is anything else.
	Linker string `json:"linker,omitempty"`
	// Args has empty strings in the place of paths of outputs.
	Args        []string `json:"args"`
	Output      int      `json:"output"`
	Directory   string   `json:"directory"`
	Environment []string `json:"environment"`
	// Source is the path of what gets compiled.
	Source string `json:"source,omitempty"`
	// Headers is the digest of a list of headers that it may include. That also has the
	// directories, with a slash at the end, that have to exist for paths with "..".
	Headers string `json:"headers,omitempty"`
	// Inputs are files that the linker uses, by their index in Args.
	Inputs map[int]*Input `json:"inputs,omitempty"`
	// Files has the digests of others that options of the linker refer to, by their path.
	Files map[string]string `json:"files,omitempty"`
	// Programs has what the element itself builds of the programs above, and scripts that these
	// use, by their path. These are there if a project builds a compiler, and then runs that.
	Programs map[string]*Input `json:"programs,omitempty"`
	// Modules are the recipes that create the modules of C++ that it imports, each after those
	// that it takes itself.
	Modules []string `json:"modules,omitempty"`
	// Runpath has the directories that the output has to search for libraries.
	Runpath string `json:"runpath,omitempty"`
	// Partial is whether the linker creates an object out of others. Merging some doesn't need a
	// recipe of its own, unlike selecting members of an archive.
	Partial bool `json:"partial,omitempty"`
	// Map is the index of the path to describe the output at, or zero. It has a prefix if it is
	// part of the option.
	Map int `json:"map,omitempty"`
	// Searched has the names of libraries that only the linker itself finds.
	Searched []string `json:"searched,omitempty"`
	// Crate is there if it is a crate, in the language Rust. The driver then is that of the
	// linker, and Output the index of the directory of the outputs. Headers are the files of
	// the package, and the keys of Inputs just numbers.
	Crate *Crate `json:"crate,omitempty"`
	// Part is the name of an output of the only one in Inputs, which is a crate, or PartMap.
	Part string `json:"part,omitempty"`
}

// PartMap is for what the linker describes its output in.
const PartMap = "map"

// Crate is what recipes of these have in addition.
type Crate struct {
	Name string `json:"name"`
	// Rustc is the path of the compiler.
	Rustc string `json:"rustc"`
	// Outputs are names of files, other than those that only are for Cargo.
	Outputs []string `json:"outputs"`
}

// Links returns whether the linker creates any of the outputs.
func (c *Crate) Links() bool {
	return slices.ContainsFunc(c.Outputs, func(name string) bool { return path.Ext(name) != ".rlib" && path.Ext(name) != ".rmeta" })
}

// OutputDirectory returns the path of that of a crate.
func (r *Recipe) OutputDirectory() string {
	directory := r.Args[r.Output]
	if path.IsAbs(directory) {
		return path.Clean(directory)
	}
	return path.Join(r.Directory, directory)
}

// PartMember is the name of the member of archives that are placeholders themselves, other
// than archives that have some.
const PartMember = "stand-in-part.o"

// Input is a file that the linker uses. Builds may change or delete it later on,
// so this has what it consists of.
type Input struct {
	// Path is that of the file. It is the only field for those of the system.
	Path string `json:"path"`
	// Recipes are the digests of those of a placeholder. An object that consists
	// of others has several.
	Recipes []string `json:"recipes,omitempty"`
	// Members are what an archive consists of.
	Members []*Input `json:"members,omitempty"`
	Archive bool     `json:"archive,omitempty"`
	// Contents is the digest of the contents of any other file.
	Contents string `json:"contents,omitempty"`
}

// IsExternal returns whether it is a file that the element didn't create.
func (i *Input) IsExternal() bool {
	return len(i.Recipes) == 0 && !i.Archive && i.Contents == ""
}

// AllRecipes returns the digests for this and all members.
func (i *Input) AllRecipes() []string {
	result := slices.Clone(i.Recipes)
	for _, m := range i.Members {
		result = append(result, m.AllRecipes()...)
	}
	return result
}

// HasContents returns whether this or a member is an actual file, rather than a placeholder.
func (i *Input) HasContents() bool {
	return i.Contents != "" || slices.ContainsFunc(i.Members, (*Input).HasContents)
}

// Marker is what placeholders contain, followed by the digest of a recipe.
const Marker = "compiler-stand-in recipe "

// Markers matches it, including the digest.
var Markers = regexp.MustCompile(Marker + "([0-9a-f]{32})")

// Digest identifies contents by 32 characters.
func Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:16])
}

// Describe returns what a file consists of, given its contents. For those that aren't a
// placeholder, or an archive with these, it calls a function with the digest.
func Describe(path string, data []byte, store func(digest string, data []byte) error) (*Input, error) {
	result := &Input{Path: path}
	if IsArchive(data) {
		result.Archive = true
		members, err := ArchiveMembers(path, data)
		if err != nil {
			return nil, err
		}
		for _, m := range members {
			described, err := Describe(m.Name, m.Data, store)
			if err != nil {
				return nil, err
			}
			result.Members = append(result.Members, described)
		}
		if len(members) == 1 && members[0].Name == PartMember {
			return &Input{Path: path, Recipes: result.Members[0].Recipes}, nil
		}
		return result, nil
	}
	if bytes.HasPrefix(data, []byte("\x7fELF")) {
		for _, match := range Markers.FindAllSubmatch(data, -1) {
			if name := string(match[1]); !slices.Contains(result.Recipes, name) {
				result.Recipes = append(result.Recipes, name)
			}
		}
	}
	if len(result.Recipes) > 0 {
		return result, nil
	}
	result.Contents = Digest(data)
	return result, store(result.Contents, data)
}
