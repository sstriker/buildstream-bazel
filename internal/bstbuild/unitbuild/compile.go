package unitbuild

import (
	"fmt"
	"os"
	"slices"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/actionbox"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/units"
)

// Compile compiles a group that Distribute created, with the output <id>.o for each recipe.
// The sandbox only needs to have the compiler, and what that comes with.
func Compile(s *actionbox.Sandbox, root, rootfs, group, output string) error {
	if err := os.MkdirAll(output, 0o755); err != nil {
		return err
	}
	recipes, err := units.LoadRecipes(group)
	if err != nil || len(recipes) == 0 {
		return err
	}
	directories, err := readDirectories(group)
	if err != nil {
		return err
	}
	b, err := newBox(s, root, rootfs)
	if err != nil {
		return err
	}
	defer b.remove()
	if err := b.overlay(group + "/root"); err != nil {
		return err
	}
	if err := b.directories(directories); err != nil {
		return err
	}
	for _, r := range recipes {
		if err := b.makeExecutable(r); err != nil {
			return err
		}
	}
	return parallel(artifact.SortedKeys(recipes), func(id string) error {
		if err := b.compile(id, recipes[id]); err != nil {
			return fmt.Errorf("%s: %w", recipes[id].Source, err)
		}
		return files.CopyContents(b.output(id+".o"), output+"/"+id+".o")
	})
}

// makeExecutable is for what the element built itself of what a recipe runs.
func (b *box) makeExecutable(r *units.Recipe) error {
	for name := range r.Programs {
		full, err := b.tree.Locate(name)
		if err != nil {
			return err
		}
		if err := os.Chmod(full, 0o755); err != nil {
			return err
		}
	}
	return nil
}

func (b *box) compile(id string, r *units.Recipe) error {
	assembly := outputs + "/" + id + ".s"
	args := slices.Clone(r.Args)
	args[r.Output] = assembly
	if _, err := b.run(r.Directory, r.Environment, append([]string{r.Compiler}, args...)...); err != nil {
		return err
	}
	defer os.Remove(b.output(id + ".s"))
	_, err := b.run(r.Directory, r.Environment, slices.Concat(
		[]string{r.Driver}, r.Machine, []string{"-c", "-x", "assembler", "-o", outputs + "/" + id + ".o", assembly},
	)...)
	return err
}
