package unitbuild

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"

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
	imported, err := units.ReadRecipes(group + "/" + modules)
	if err != nil {
		return err
	}
	for _, r := range imported {
		if err := b.makeExecutable(r); err != nil {
			return err
		}
	}
	compile := func(id string) error {
		if err := b.compile(id, recipes[id]); err != nil {
			return fmt.Errorf("%s: %w", recipes[id].Source, err)
		}
		return files.CopyContents(b.output(id+".o"), output+"/"+id+".o")
	}
	var importing, others []string
	for _, id := range artifact.SortedKeys(recipes) {
		if len(recipes[id].Modules) > 0 {
			importing = append(importing, id)
		} else if imported[id] == nil {
			others = append(others, id)
		}
	}
	failures := make([]error, 2)
	var running sync.WaitGroup
	running.Go(func() { failures[0] = parallel(others, compile) })
	running.Go(func() {
		if failures[1] = b.compileModules(importing, recipes, imported); failures[1] == nil {
			failures[1] = parallel(importing, compile)
		}
	})
	running.Wait()
	if err := errors.Join(failures...); err != nil {
		return err
	}
	for id := range imported {
		if recipes[id] != nil && len(recipes[id].Modules) == 0 {
			if err := files.CopyContents(b.output(id+".o"), output+"/"+id+".o"); err != nil {
				return err
			}
		}
	}
	return nil
}

// compileModules compiles what others import. The compiler writes that in the directory it runs
// in, besides the object, which the group only needs if that is one of its own. This can't be
// at the same time as something that imports it, or that writes the same.
func (b *box) compileModules(importing []string, recipes, imported map[string]*units.Recipe) error {
	compiled := map[string]bool{}
	for _, id := range importing {
		for _, module := range recipes[id].Modules {
			if compiled[module] {
				continue
			}
			compiled[module] = true
			if err := b.compile(module, imported[module]); err != nil {
				return fmt.Errorf("%s: %w", imported[module].Source, err)
			}
		}
	}
	return nil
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
