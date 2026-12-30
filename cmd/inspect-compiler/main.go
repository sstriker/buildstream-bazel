// inspect-compiler finds out which compiler an element builds with, by asking those in
// its sandbox. The arguments are those of build-element. The element has type "compiler",
// and the output has the file files/compiler.json. See internal/bstbuild/compilers.
package main

import (
	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/compilers"
)

func main() {
	bstbuild.Main(map[string]bstbuild.Kind{"compiler": compilers.Inspect})
}
