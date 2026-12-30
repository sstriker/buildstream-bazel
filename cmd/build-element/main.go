// build-element builds a BuildStream element with its own commands. See
// internal/bstbuild for how, and build-image for elements that combine others.
package main

import "github.com/sstriker/buildstream-bazel/internal/bstbuild"

func main() {
	bstbuild.Main(nil)
}
