package main

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/converter/ir"
	"github.com/sstriker/buildstream-bazel/internal/manifest"
	"github.com/sstriker/buildstream-bazel/internal/sliceutil"
)

// With --build-environment's shared_libraries, a library that the build linked as a
// shared one gets a cc_shared_library() next to its cc_library(), like
// convert-element-cmake has with --emit-shared-libraries. Those that were linked to
// it have that in dynamic_deps, so what gets built consists of the same files as the
// original.

const (
	sharedSuffix = "_shared"
	// linkableMoreThanOnce is a tag for what more than one shared library can
	// consist of.
	linkableMoreThanOnce = "LINKABLE_MORE_THAN_ONCE"
)

// sharedLibrary is what a cc_shared_library() has in addition to the objects.
type sharedLibrary struct {
	name   string
	flags  []string
	inputs []string
}

// linkerOptions are those of the linker that matter to what a shared library is,
// and tell whether an argument follows. Other options are about where the build finds
// things, or up to the toolchain.
var linkerOptions = map[string]bool{
	"soname": true, "h": true, "init": true, "fini": true, "e": true, "entry": true, "exclude-libs": true, "u": true,
	"undefined": true, "auxiliary": true, "filter": true, "f": true, "F": true,
	"Bsymbolic": false, "Bsymbolic-functions": false, "default-symver": false, "no-gc-sections": false,
}

// linkerFiles are options whose argument is a file.
var linkerFiles = map[string]bool{"version-script": true, "dynamic-list": true, "retain-symbols-file": true}

// security are the arguments of -z that toolchains have.
var security = map[string]bool{"relro": true, "now": true, "lazy": true, "noexecstack": true, "defs": true, "text": true, "norelro": true}

// loadedName returns the name that programs load a shared library by. Bazel creates no
// symlinks, so the file has to have that name as well.
func (c *command) loadedName() string {
	for i, flag := range c.linkerFlags {
		name, value, joined := strings.Cut(strings.TrimLeft(flag, "-"), "=")
		if name != "soname" && name != "h" {
			continue
		}
		if !joined && i+1 < len(c.linkerFlags) {
			value = c.linkerFlags[i+1]
		}
		if value != "" && !strings.Contains(value, "/") {
			return value
		}
	}
	return filepath.Base(c.out)
}

// searchedDirectories returns the flags for where to look for libraries at run time, except
// for directories of the build.
func (t *builtTree) searchedDirectories(c *command) []string {
	var flags []string
	for i, flag := range c.linkerFlags {
		name, value, joined := strings.Cut(strings.TrimLeft(flag, "-"), "=")
		if name != "rpath" && name != "R" {
			continue
		}
		if !joined && i+1 < len(c.linkerFlags) {
			value = c.linkerFlags[i+1]
		}
		for directory := range strings.SplitSeq(value, ":") {
			_, inside := t.relative(directory)
			if option := "-Wl,-rpath," + directory; !inside && strings.HasPrefix(directory, "/") && !slices.Contains(flags, option) {
				flags = append(flags, option)
			}
		}
	}
	return flags
}

// addSharedLibraries determines which targets have a cc_shared_library().
func (t *builtTree) addSharedLibraries(links map[string]*command) {
	t.shared = map[string]*sharedLibrary{}
	if !t.environment.SharedLibraries {
		return
	}
	names := map[string]int{}
	for _, c := range links {
		names[c.loadedName()]++
	}
	for name, c := range links {
		if _, exists := links[name+sharedSuffix]; exists {
			continue
		}
		file := c.loadedName()
		if names[file] > 1 {
			file = name + "/" + file
		}
		if flags, inputs, ok := t.sharedOptions(c); ok {
			t.shared[name] = &sharedLibrary{name: file, flags: flags, inputs: inputs}
		} else {
			output, _ := t.relative(c.out)
			t.refused = append(t.refused, refusal{Output: output, Reason: "the linker uses a file that isn't part of the tree"})
		}
	}
}

// sharedOptions returns the options to link a shared library with, and the files that
// these refer to.
func (t *builtTree) sharedOptions(c *command) (flags, inputs []string, ok bool) {
	arguments := c.linkerFlags
	for i := 0; i < len(arguments); i++ {
		if !strings.HasPrefix(arguments[i], "-") {
			continue
		}
		name, value, joined := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(arguments[i], "-"), "-"), "=")
		argument, known := linkerOptions[name]
		takesNext := known && argument || linkerFiles[name] || name == "z"
		if takesNext && !joined {
			if i++; i == len(arguments) {
				break
			}
			value = arguments[i]
		}
		switch {
		case name == "z" && !security[value]:
			flags = append(flags, "-Wl,-z,"+value)
		case linkerFiles[name]:
			file, inside := t.relative(absolute(c.cwd, value))
			if !inside || !t.exists(absolute(c.cwd, value)) {
				return nil, nil, false
			}
			flags = append(flags, "-Wl,--"+name+"=$(location "+file+")")
			inputs = append(inputs, file)
		case known && argument:
			flags = append(flags, "-Wl,-"+name+","+value)
		case known:
			flags = append(flags, "-Wl,-"+name)
		}
	}
	for i, flag := range c.copts {
		if flag == "-nostdlib" || flag == "-nodefaultlibs" || flag == "-nostartfiles" {
			flags = append(flags, flag)
		} else if i > 0 && c.copts[i-1] == "-u" {
			flags = append(flags, "-Wl,-u,"+flag)
		}
	}
	return append(flags, t.searchedDirectories(c)...), sliceutil.SortedUnique(inputs), true
}

// addDynamic is for a library that the build linked in a way that prefers a shared one. The
// arguments are those of addLibrary.
func (t *builtTree) addDynamic(m *module, target string, fromTree bool, export *manifest.Export) {
	switch {
	case target != "" && (fromTree || export == nil):
		if target != m.name && t.shared[target] != nil {
			m.dynamic = append(m.dynamic, ":"+target+sharedSuffix)
		}
	case export != nil && export.SharedLabel != "" && t.environment.SharedLibraries:
		m.dynamic = append(m.dynamic, export.SharedLabel)
		m.differs = m.differs || export.LinkedStatically
	}
}

// addIndirect adds the shared libraries that static ones use to all that link these, and
// their options.
func addIndirect(libraries, programs []*module) {
	byName := map[string]*module{}
	for _, m := range libraries {
		byName[":"+m.name] = m
	}
	var visit func(m, to *module, seen map[*module]bool)
	visit = func(m, to *module, seen map[*module]bool) {
		for _, dep := range m.deps {
			other := byName[dep]
			if other == nil || seen[other] || slices.Contains(to.dynamic, dep+sharedSuffix) {
				continue
			}
			seen[other] = true
			to.differs = to.differs || other.differs
			for _, option := range other.options {
				if !slices.Contains(to.options, option) && !slices.Contains(to.staticOptions, option) {
					to.staticOptions = append(to.staticOptions, option)
				}
			}
			for _, label := range other.dynamic {
				if label != ":"+to.name+sharedSuffix {
					to.dynamic = append(to.dynamic, label)
				}
			}
			visit(other, to, seen)
		}
	}
	for _, m := range slices.Concat(libraries, programs) {
		visit(m, m, map[*module]bool{m: true})
		m.dynamic = sliceutil.SortedUnique(m.dynamic)
	}
}

// addShared makes the target of a library a shared one as well.
func (m *module) addShared(target *ir.Target, objects []string) {
	if m.installed == nil {
		return
	}
	target.SharedLibName = m.installed.name
	// Bazel leaves out those of libraries without any code, like this one, and static ones
	// that it consists of.
	target.SharedLibUserLinkFlags = slices.Concat(m.installed.flags, m.options, m.staticOptions)
	target.SharedLibAdditionalLinkerInputs = m.installed.inputs
	target.SharedLibDynamicDeps = m.dynamic
	// The library itself has no objects.
	for _, name := range objects {
		if !slices.Contains(m.shared, name) {
			target.SharedLibExports = append(target.SharedLibExports, ":"+name)
		}
	}
}

// tags returns those of a target that compiles something of a module.
func (t *builtTree) tags(m *module, lent bool) []string {
	if !t.environment.SharedLibraries || m.installed != nil && !lent {
		return nil
	}
	return []string{linkableMoreThanOnce}
}

// builtBy returns the labels of targets by the path of what the build created, unless they
// link to something else than that did.
func (t *builtTree) builtBy() map[string]string {
	result := map[string]string{}
	for _, m := range t.converted {
		if m.differs {
			continue
		}
		if output, ok := t.relative(m.link.out); ok {
			result[output] = "//:" + m.name
			if m.installed != nil && m.link.shared {
				result[output] += sharedSuffix
			}
		}
		if m.installed != nil && !m.link.shared {
			if output, ok := t.relative(t.sharedLinks[m.name].out); ok {
				result[output] = "//:" + m.name + sharedSuffix
			}
		}
	}
	if t.processes != nil {
		t.processes.addOutputs(result)
	}
	return result
}
