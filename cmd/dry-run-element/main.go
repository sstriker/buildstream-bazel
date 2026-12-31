// Command dry-run-element converts an element by running its commands without compiling
// anything.
//
//	dry-run-element <compiler-stand-in> <options.json> <sources> <rootfs> <output> [<name>=<artifact>...]
//
// See internal/bstbuild/dryrun for how, and internal/bstbuild/introspect for the output.
package main

import (
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/dryrun"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/introspect"
)

func main() {
	introspect.Main(dryrun.Execute)
}
