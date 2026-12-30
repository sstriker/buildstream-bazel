// Package recognize finds out what a toolchain consists of by asking its compiler,
// and which toolchains are the same. It doesn't depend on the names of what
// provides them.
package recognize

import (
	"regexp"
)

// family is what this has to know about compilers of a kind. All else is the same
// for those that have the command line of GCC.
type family struct {
	name string
	// version matches the output of -v.
	version *regexp.Regexp
	// private is the option that prints the directory that only this compiler uses,
	// or a file in it.
	private string
	// programs are those that the compiler runs, or that builds run along with it.
	// These can be absent.
	programs []string
}

// binutils are the programs that builds need in addition to a compiler.
var binutils = []string{"ar", "as", "ld", "nm", "objcopy", "objdump", "ranlib", "strip"}

// families has Clang first, as its output mentions that of GCC.
var families = []family{
	{
		name:    "clang",
		version: regexp.MustCompile(`(?m)\bclang version (\d[\w.]*)`),
		private: "-print-resource-dir",
		programs: append([]string{
			"ld.lld", "llvm-ar", "llvm-nm", "llvm-objcopy", "llvm-objdump", "llvm-ranlib", "llvm-strip",
		}, binutils...),
	},
	{
		name:     "gcc",
		version:  regexp.MustCompile(`(?m)^gcc version (\d[\w.]*)`),
		private:  "-print-libgcc-file-name",
		programs: append([]string{"cc1", "cc1plus", "collect2", "lto-wrapper", "lto1"}, binutils...),
	},
}

// driver matches names that compilers have. Only their output tells what these are.
var driver = regexp.MustCompile(`^(?:.*-)?(cc|c89|c99|gcc|clang|c\+\+|g\+\+|clang\+\+)(?:-\d[\d.]*)?$`)

// counterparts are the names that drivers of the same toolchain have.
var counterparts = map[string]string{
	"cc": "c++", "gcc": "g++", "clang": "clang++", "c++": "cc", "g++": "gcc", "clang++": "clang",
}

// language returns the language that a driver links programs of, or nothing if the
// name isn't that of one.
func language(name string) string {
	match := driver.FindStringSubmatch(name)
	switch {
	case match == nil:
		return ""
	case match[1][len(match[1])-1] == '+':
		return "c++"
	}
	return "c"
}

// identify returns the family of a compiler, and its version, given what -v prints.
func identify(output string) (*family, string) {
	for i, f := range families {
		if match := f.version.FindStringSubmatch(output); match != nil {
			return &families[i], match[1]
		}
	}
	return nil, ""
}
