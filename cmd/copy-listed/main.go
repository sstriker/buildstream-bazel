// Command copy-listed copies some files of a directory to another.
//
//	copy-listed <source> <destination> <list.json>...
//
// Each list has paths of these files. If none does, the destination isn't created.
package main

import (
	"fmt"
	"os"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/program"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

func copyListed(source, destination string, lists []string) error {
	for _, list := range lists {
		var names []string
		if err := pyjson.ReadFile(list, &names); err != nil {
			return err
		}
		for _, name := range names {
			name = pyjson.Decode(name)
			if err := files.CopyContents(source+"/"+name, destination+"/"+name); err != nil {
				return err
			}
		}
	}
	return nil
}

func main() {
	program.Main(func(*os.File) error {
		if len(os.Args) < 3 {
			return fmt.Errorf("usage: %s <source> <destination> [<list.json>...]", os.Args[0])
		}
		return copyListed(os.Args[1], os.Args[2], os.Args[3:])
	})
}
