// Command configure-element runs the commands that configure an element, for
// dry-run-element to continue with the result.
//
//	configure-element <build-tracer> <options.json> <sources> <rootfs> <output> [<name>=<artifact>...]
//
// See internal/bstbuild/configure for the output.
package main

import (
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/configure"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/introspect"
)

func main() {
	introspect.Main(configure.Execute)
}
