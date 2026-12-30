// build-image is like build-element, for elements that combine the results of
// many others.
package main

import (
	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/images"
)

func main() {
	bstbuild.Main(images.Kinds)
}
