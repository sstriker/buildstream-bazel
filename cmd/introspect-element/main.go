// Command introspect-element converts an element by asking its build system what it would
// build.
//
//	introspect-element <converter> <options.json> <sources> <rootfs> <output> [<name>=<artifact>...]
//
// See internal/bstbuild/introspect for the output.
package main

import "github.com/sstriker/buildstream-bazel/internal/bstbuild/introspect"

func main() {
	introspect.Main((*introspect.Conversion).Execute)
}
