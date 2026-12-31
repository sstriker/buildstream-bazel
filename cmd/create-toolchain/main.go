// Command create-toolchain makes the compiler of an element's sandbox usable without that
// sandbox.
//
//	create-toolchain <layout.json> <languages> <output> [<name>=<artifact>...]
//
// The layout is that of the element, reduced to the elements that belong to the compiler.
// The languages are those that it can link programs of, separated by commas. There are
// none if it is for building the C library. The output contains:
//
//	root/      the files of these elements
//	bin/       scripts that run the compiler and other tools, with root/ as the
//	           directory that has the headers and libraries to use
//	gcc/       scripts that let the compiler find the programs that it runs
//
// These scripts have the tools use the dynamic linker and libraries of root/, as the ones
// of the system that they run on may be older.
package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/patterns"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/program"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

var (
	tools     = []string{"ar", "as", "c++", "cpp", "g++", "gcc", "gcov", "ld", "nm", "objcopy", "objdump", "ranlib", "strip"}
	compilers = map[string]bool{"c++": true, "cpp": true, "g++": true, "gcc": true}

	// internal has the programs that GCC runs.
	internal = []string{"cc1", "cc1plus", "collect2", "lto-wrapper", "lto1", "as", "ld", "ld.bfd", "nm", "strip"}

	unused = patterns.Full(
		`(usr/)?share/.*|(.*/)?lib/debug/.*|(cross|usr)/share/.*|.*\.(la|py|pyc|debug)|(.*/)?lib[^/]*/([^/]*-linux-gnu/)?(git-core|locale|gconv|perl5|python[\d.]*)/.*` +
			`|.*/(cc1obj|cc1objplus|f951|gnat1|gm2.*|cc1gm2|cobol1|d21|go1|jit.*|libgccjit\..*)`)
	namedByScripts = patterns.Full(`ld-linux.*|lib(c|m|mvec|pthread|c_nonshared|pthread_nonshared)\.(a|so(\..*)?)`)
	sharedLibrary  = patterns.Full(`lib.*\.so(\.\d+)?`)
)

const script = `#!/bin/sh
here=${0%%/*}
case $here in /*) ;; *) here=$PWD/$here ;; esac
top=${here%%/*}
root=$top/root
lib=%[1]s
%[2]sexec "$root/%[3]s" --library-path "$lib" --argv0 "$root/%[4]s" "$root/%[4]s"%[5]s "$@"
`

// tests are programs that the compilers have to be able to create.
var tests = []struct{ compiler, language, source string }{
	{"gcc", "c", "#include <stdio.h>\nint main(void) { return puts(\"\") < 0; }\n"},
	{"g++", "c++", "#include <iostream>\nint main() { std::cout << 1; }\n"},
}

type toolchain struct {
	layout []bstbuild.Location
	output string
	root   string
	// files has all paths relative to the root, in order.
	files []string
	// loader and libraryPath are what programs need to run.
	loader, libraryPath string
}

// stage puts all files in place. There are no symlinks, which Bonanza would alter.
func (t *toolchain) stage(artifacts map[string]*artifact.Artifact) error {
	tree, err := artifact.NewTree(t.root)
	if err != nil {
		return err
	}
	for _, location := range t.layout {
		for _, name := range location.Elements {
			a := artifacts[name]
			if a == nil {
				return fmt.Errorf("there is no artifact of %s", name)
			}
			if err := a.Stage(tree, location.Directory, func(name string) bool {
				return !unused.MatchString(name+"/") && !unused.MatchString(name)
			}); err != nil {
				return fmt.Errorf("staging %s: %w", name, err)
			}
		}
	}
	if err := t.replaceLinks(); err != nil {
		return err
	}
	return files.Visit(t.root, func(name string, _ fs.DirEntry) error {
		t.files = append(t.files, name)
		return nil
	})
}

// replaceLinks has other names of the same files instead of symlinks.
func (t *toolchain) replaceLinks() error {
	targets := map[string]string{}
	if err := files.Visit(t.root, func(name string, entry fs.DirEntry) error {
		if entry.Type()&fs.ModeSymlink != 0 {
			targets[name] = t.root + "/" + artifact.Follow(t.root, name)
		}
		return nil
	}); err != nil {
		return err
	}
	links := artifact.SortedKeys(targets)
	for _, link := range links {
		if err := os.Remove(t.root + "/" + link); err != nil {
			return err
		}
	}
	// Directories last, as these may refer to files that are links.
	for _, directories := range []bool{false, true} {
		for _, link := range links {
			target, full := targets[link], t.root+"/"+link
			if !artifact.Exists(target) || artifact.IsDirectory(target) != directories || !artifact.IsDirectory(path.Dir(full)) {
				continue
			}
			if err := replaceLink(target, full); err != nil {
				return err
			}
		}
	}
	return nil
}

func replaceLink(target, full string) error {
	if !artifact.IsDirectory(target) {
		return os.Link(target, full)
	}
	// Such as lib64. Only linker scripts refer to files by these names.
	return files.Visit(target, func(name string, _ fs.DirEntry) error {
		if !namedByScripts.MatchString(path.Base(name)) {
			return nil
		}
		return errors.Join(os.MkdirAll(path.Dir(full+"/"+name), 0o755), os.Link(target+"/"+name, full+"/"+name))
	})
}

// find returns the first file that matches any of these expressions, or else nothing.
func (t *toolchain) find(expressions ...string) string {
	for _, expression := range expressions {
		if i := slices.IndexFunc(t.files, patterns.Full(expression).MatchString); i >= 0 {
			return t.files[i]
		}
	}
	return ""
}

func (t *toolchain) findProgram(name, prefix string) string {
	expression := `bin/([\w.]+-[\w.-]+-)?` + regexp.QuoteMeta(name)
	return t.find(prefix+expression, "usr/"+expression)
}

func (t *toolchain) writeScript(name, program, flags, prepare string) error {
	full := t.output + "/" + name
	if err := os.MkdirAll(path.Dir(full), 0o755); err != nil {
		return err
	}
	return files.WriteProgram(full, fmt.Sprintf(script, t.libraryPath, prepare, t.loader, program, flags))
}

// findLibraries finds out what programs need to run.
func (t *toolchain) findLibraries() error {
	t.loader = t.find(`usr/lib/x86_64-linux-gnu/ld-linux-x86-64\.so\.2`, `(usr/)?lib(64)?/ld-linux-x86-64\.so\.2`)
	zlib := t.find(`(usr/)?lib.*/libz\.so\.1`)
	if t.loader == "" || zlib == "" {
		return errors.New("there are no libraries to run the compiler with")
	}
	// Those of the C library, and any that the tools come with.
	directories := []string{path.Dir(t.loader), path.Dir(zlib)}
	for _, name := range t.files {
		if strings.HasPrefix(name, "cross/") && sharedLibrary.MatchString(path.Base(name)) {
			directories = append(directories, path.Dir(name))
		}
	}
	var unique []string
	for _, directory := range directories {
		if directory = "$root/" + directory; !slices.Contains(unique, directory) {
			unique = append(unique, directory)
		}
	}
	t.libraryPath = strings.Join(unique, ":")
	return nil
}

func (t *toolchain) create() error {
	// Cross compilers are in /cross. They come with libraries for another
	// location, whereas the tools themselves use those of the seed.
	prefix := "cross/"
	if t.find(prefix+`bin/([\w.-]+-)?gcc`) == "" {
		prefix = "usr/"
	}
	if err := t.findLibraries(); err != nil {
		return err
	}
	compiler := t.find(prefix + `libexec/gcc/.*/cc1`)
	if compiler == "" {
		return errors.New("there is no compiler")
	}
	sysroot := "$root"
	if i := slices.IndexFunc(t.layout, func(l bstbuild.Location) bool { return l.Directory != "/" }); i >= 0 {
		sysroot = strings.TrimRight(sysroot+t.layout[i].Directory, "/")
	}
	// Workers run every action in another directory, which debug information
	// should not refer to.
	flags := ` -B"$top/gcc/" --sysroot="` + sysroot + `" -no-canonical-prefixes -fno-canonical-system-headers` +
		` -ffile-prefix-map="$(pwd -P)=."` +
		// Bazel orders static libraries by dependency, which converted
		// targets don't know. cc_config.bzl has the end of the group.
		// What elements link dynamically is static after conversion.
		// Like with shared libraries, the first definition is used
		// if there are more, as is the case for tests of OpenSSL.
		` -Wl,-z,muldefs -Wl,--start-group`
	prepare := `export GCC_EXEC_PREFIX="$root/` + prefix + "lib/gcc/\"\n"
	for _, name := range tools {
		program := t.findProgram(name, prefix)
		if program == "" {
			continue
		}
		var err error
		if compilers[name] {
			err = t.writeScript("bin/"+name, program, flags, prepare)
		} else {
			err = t.writeScript("bin/"+name, program, "", "")
		}
		if err != nil {
			return err
		}
	}
	return t.writeInternal(path.Dir(compiler), prefix)
}

func (t *toolchain) writeInternal(libexec, prefix string) error {
	for _, name := range internal {
		program := libexec + "/" + name
		if !artifact.Exists(t.root + "/" + program) {
			program = ""
			if name == "ld.bfd" || artifact.Exists(t.output+"/bin/"+name) {
				program = t.findProgram(name, prefix)
			}
		}
		if program == "" {
			continue
		}
		if err := t.writeScript("gcc/"+name, program, "", ""); err != nil {
			return err
		}
	}
	return nil
}

// test fails if the compiler can't create programs.
func (t *toolchain) test(log io.Writer, languages []string) error {
	selected, options := slices.Clone(tests), []string{}
	selected = slices.DeleteFunc(selected, func(test struct{ compiler, language, source string }) bool {
		return !slices.Contains(languages, test.language)
	})
	if len(selected) == 0 {
		// Builds the C library, and is not used for anything else.
		selected, options = tests[:1:1], []string{"-c"}
		selected = slices.Clone(selected)
		selected[0].source = "int main(void) { return 0; }\n"
	}
	here, err := os.Getwd()
	if err != nil {
		return err
	}
	for _, test := range selected {
		// Actions refer to it by a relative path.
		compiler, err := filepath.Rel(here, t.output+"/bin/"+test.compiler)
		if err != nil {
			return err
		}
		command := exec.Command("./"+compiler, append([]string{"-x", test.language, "-", "-o", "test.out", "-O2"}, options...)...)
		command.Stdin, command.Stdout, command.Stderr = strings.NewReader(test.source), log, log
		if err := command.Run(); err != nil {
			return fmt.Errorf("%s does not work: %w", test.compiler, err)
		}
		if err := os.Remove("test.out"); err != nil {
			return err
		}
	}
	return nil
}

func main() {
	program.Main(func(log *os.File) error {
		if len(os.Args) < 4 {
			return fmt.Errorf("usage: %s <layout.json> <languages> <output> [<name>=<artifact>...]", os.Args[0])
		}
		t := &toolchain{}
		if err := pyjson.ReadFile(os.Args[1], &t.layout); err != nil {
			return err
		}
		var err error
		if t.output, err = filepath.Abs(os.Args[3]); err != nil {
			return err
		}
		t.root = t.output + "/root"
		artifacts, err := artifact.LoadAll(os.Args[4:])
		if err != nil {
			return err
		}
		if err := t.stage(artifacts); err != nil {
			return err
		}
		if err := t.create(); err != nil {
			return err
		}
		return t.test(log, strings.Split(os.Args[2], ","))
	})
}
