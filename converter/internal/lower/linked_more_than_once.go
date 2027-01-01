package lower

import (
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/converter/ir"
)

// linkableMoreThanOnceTag makes cc_shared_library and what uses it accept that a static library
// is linked into several of them.
const linkableMoreThanOnceTag = "LINKABLE_MORE_THAN_ONCE"

// markLinkedMoreThanOnce tags the static libraries that end up in a program more than once: in a
// shared library that the program uses, and in the program itself or another shared library that
// it uses. Bazel refuses these, as it's better if one shared library exports them to the others.
// CMake projects do link them like that, and may have to: libclang only exports its C interface,
// and LLVM's c-index-test uses C++ classes of the same static libraries as well.
func markLinkedMoreThanOnce(pkg *ir.Package) {
	byName := map[string]*ir.Target{}
	for i := range pkg.Targets {
		byName[pkg.Targets[i].Name] = &pkg.Targets[i]
	}
	for i := range pkg.Targets {
		t := &pkg.Targets[i]
		shared := sharedLibrariesOf(t, byName)
		if len(shared) == 0 {
			continue
		}
		linked := linkedStatically(t, shared, byName)
		for name := range shared {
			for lib := range linkedStatically(byName[name], shared, byName) {
				if linked[lib] && !slices.Contains(byName[lib].Tags, linkableMoreThanOnceTag) {
					byName[lib].Tags = append(byName[lib].Tags, linkableMoreThanOnceTag)
				}
				linked[lib] = true
			}
		}
	}
}

// sharedLibrariesOf returns the names of the shared libraries that t uses, also through others.
func sharedLibrariesOf(t *ir.Target, byName map[string]*ir.Target) map[string]bool {
	found := map[string]bool{}
	todo := slices.Concat(t.DynamicDeps, t.SharedLibDynamicDeps)
	for len(todo) > 0 {
		name := strings.TrimSuffix(bareDepName(todo[0]), "_shared")
		todo = todo[1:]
		if lib := byName[name]; lib != nil && !found[name] {
			found[name] = true
			todo = append(todo, lib.SharedLibDynamicDeps...)
		}
	}
	return found
}

// linkedStatically returns the names of the libraries with code that are linked into t, which
// excludes the ones in shared.
func linkedStatically(t *ir.Target, shared map[string]bool, byName map[string]*ir.Target) map[string]bool {
	linked, seen := map[string]bool{}, map[string]bool{t.Name: true}
	todo := []*ir.Target{t}
	for len(todo) > 0 {
		user := todo[0]
		todo = todo[1:]
		for _, label := range slices.Concat(user.Deps, user.ImplementationDeps) {
			name := bareDepName(label)
			lib := byName[name]
			if lib == nil || lib.Kind != ir.KindCCLibrary || seen[name] || shared[name] {
				continue
			}
			seen[name] = true
			if len(lib.Srcs) > 0 {
				linked[name] = true
			}
			todo = append(todo, lib)
		}
	}
	return linked
}
