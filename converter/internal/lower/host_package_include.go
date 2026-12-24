package lower

import (
	"path"
	"strings"

	"github.com/sstriker/buildstream-bazel/converter/ir"
)

// recordOutOfTreeInclude records an include directory of a target that is in
// neither the source nor the build directory: as a dependency on whatever
// provides it, as an audit tag, or as a copt.
func recordOutOfTreeInclude(irt *ir.Target, dir, hostPrefix string, imports umbrellaResolver) {
	// find_package whole-include-tree umbrella: a
	// find_package(<Pkg>) puts Pkg's entire include
	// dir on this target's compile line (the dir
	// resolves outside the source/build tree, so we'd
	// otherwise drop it here). If the imports manifest
	// declared this dir as one of an element's
	// UmbrellaIncludeRoots, add the element's umbrella
	// label to deps instead — a cc_library re-exporting
	// the package's full public header surface — so
	// headers the consumer #includes but never linked a
	// specific target for (absl/functional/overload.h
	// from protobuf, never in protobuf_ABSL_USED_TARGETS)
	// resolve under Bazel's strict per-target headers.
	umbrella := imports.UmbrellaForIncludeDir(dir)
	if umbrella != "" {
		irt.Deps = appendUnique(irt.Deps, umbrella)
	}
	if relUnder, inside := relativeIfInside(hostPrefix, dir); hostPrefix != "" && inside {
		irt.Tags = appendUnique(irt.Tags, "cmake-elided-prefix-include="+relUnder)
	} else if umbrella == "" && isHostPackageInclude(dir) {
		irt.Copts = appendUnique(irt.Copts, "-isystem"+path.Clean(dir))
	}
}

// isHostPackageInclude reports whether dir belongs to a host package, but is
// not a directory that the compiler searches by itself. Examples are
// /usr/include/dbus-1.0 and /usr/lib/x86_64-linux-gnu/dbus-1.0/include. Such a
// directory needs a copt, just like a host library needs a -l<name> linkopt:
// without it, SDL's `#include <dbus/dbus.h>` fails.
func isHostPackageInclude(dir string) bool {
	dir = path.Clean(dir)
	if rest, ok := strings.CutPrefix(dir, "/usr/include/"); ok {
		// GCC searches the multiarch directory, e.g. x86_64-linux-gnu.
		return strings.Contains(rest, "/") || !strings.HasSuffix(rest, "-linux-gnu")
	}
	// The compiler's own headers live below /usr/lib too.
	rest, ok := strings.CutPrefix(dir, "/usr/lib/")
	return ok && path.Base(dir) == "include" &&
		!strings.HasPrefix(rest, "gcc") && !strings.HasPrefix(rest, "llvm")
}

// umbrellaResolver is the part of the imports manifest that tells which include
// directories belong to another element.
type umbrellaResolver interface {
	UmbrellaForIncludeDir(dir string) string
}
