// Command compare-conversions finds out what a change of the CMake converter does to the
// projects of the survey corpus, without building them.
//
//	compare-conversions [-base <commit>] [<project>...]
//
// It converts the projects of bonanza/MODULE.bazel with the converter of a commit, and with the
// one in the working tree. Then it compares the BUILD files. It fails if there are regressions:
//
//   - a project that doesn't convert any more
//   - code that includes a header which its target no longer depends on, also if that is from
//     another project of the corpus
//   - labels for which there is no target or file
//
// It lists other differences that may be intended, for somebody to check: targets that are
// gone, code that doesn't get compiled any more, include directories that libraries don't pass
// on any more, and more that is left to do.
//
// Projects get converted on this computer, with its CMake and libraries. So some can fail to
// convert with both versions.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// large is the size of an archive from which on projects get converted one at a time. The
// sources of LLVM take several gigabytes, for example.
const large = 30 << 20

var errRegressions = errors.New("there are regressions")

type settings struct {
	base, cache, keep string
	parallel, maximum int
	projects          []string
}

func run(s settings) error {
	output, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return fmt.Errorf("git rev-parse: %w", err)
	}
	repository := strings.TrimSpace(string(output))
	temporary, err := os.MkdirTemp("", "compare-conversions-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temporary)
	if err := os.MkdirAll(s.cache, 0o755); err != nil {
		return err
	}
	base, changed, err := buildVersions(repository, s.base, temporary)
	if err != nil {
		return err
	}
	if base.digest == changed.digest {
		fmt.Printf("The converter is the same as that of %s.\n", s.base)
		return nil
	}
	c := &converter{fetcher: &fetcher{directory: s.cache}, repository: repository, cache: s.cache, keep: s.keep}
	if c.corpus, err = readCorpus(filepath.Join(repository, "bonanza/MODULE.bazel")); err != nil {
		return err
	}
	if output, err = exec.Command("cmake", "--version").Output(); err != nil {
		return fmt.Errorf("cmake: %w", err)
	}
	c.environment = string(output)
	projects, err := c.corpus.selected(s.projects)
	if err != nil {
		return err
	}
	if err := c.installPrefixes(projects, temporary); err != nil {
		return err
	}
	baseResults, changedResults, err := c.convertAll(projects, base, changed, s.parallel)
	if err != nil {
		return err
	}
	if report(os.Stdout, projects, baseResults, changedResults, s.maximum) {
		return errRegressions
	}
	return nil
}

func buildVersions(repository, commit, temporary string) (base, changed *version, err error) {
	source, programs := filepath.Join(temporary, "source"), filepath.Join(temporary, "programs")
	for _, name := range []string{"base", "changed"} {
		if err := os.MkdirAll(filepath.Join(programs, name), 0o755); err != nil {
			return nil, nil, err
		}
	}
	if changed, err = buildVersion("changed", repository, filepath.Join(programs, "changed"), nil); err != nil {
		return nil, nil, err
	}
	if err := checkOut(repository, commit, source); err != nil {
		return nil, nil, err
	}
	base, err = buildVersion("base", source, filepath.Join(programs, "base"), changed)
	return base, changed, err
}

// selected returns the projects with some names, or all of them.
func (c *corpus) selected(names []string) ([]*project, error) {
	if len(names) == 0 {
		return c.projects, nil
	}
	var projects []*project
	for _, name := range names {
		i := slices.IndexFunc(c.projects, func(p *project) bool { return p.Name == name })
		if i < 0 {
			return nil, fmt.Errorf("bonanza/MODULE.bazel has no project %s", name)
		}
		projects = append(projects, c.projects[i])
	}
	return projects, nil
}

func (c *converter) installPrefixes(projects []*project, temporary string) error {
	program := filepath.Join(temporary, "install-cmake-project")
	if err := goBuild(c.repository, "./cmd/install-cmake-project", program); err != nil {
		return err
	}
	for _, p := range projects {
		for name := range p.Prefixes {
			if err := c.fetcher.install(c.corpus, name, program); err != nil {
				return err
			}
		}
	}
	return nil
}

// convertAll converts projects with both versions. Small projects are first.
func (c *converter) convertAll(projects []*project, base, changed *version, parallel int) (results, results, error) {
	var small, big []*project
	for _, p := range projects {
		archive, err := c.fetcher.fetch(p.URL, p.SHA256)
		if err != nil {
			return nil, nil, err
		}
		if info, err := os.Stat(archive); err != nil {
			return nil, nil, err
		} else if info.Size() < large {
			small = append(small, p)
		} else {
			big = append(big, p)
		}
	}
	all := map[*version]results{base: {}, changed: {}}
	var lock sync.Mutex
	var failures []error
	convert := func(v *version, p *project) {
		result, err := c.convert(v, p)
		lock.Lock()
		defer lock.Unlock()
		if err != nil {
			failures = append(failures, err)
			return
		}
		all[v][p.Name] = result
		fmt.Fprintf(os.Stderr, "converted %s (%s)\n", p.Name, v.name)
	}
	var group sync.WaitGroup
	slots := make(chan struct{}, parallel)
	for _, p := range small {
		for _, v := range []*version{base, changed} {
			slots <- struct{}{}
			group.Go(func() {
				defer func() { <-slots }()
				convert(v, p)
			})
		}
	}
	group.Wait()
	for _, p := range big {
		convert(base, p)
		convert(changed, p)
	}
	return all[base], all[changed], errors.Join(failures...)
}

func main() {
	s := settings{}
	cache, err := os.UserCacheDir()
	if err != nil {
		cache = os.TempDir()
	}
	flag.StringVar(&s.base, "base", "HEAD", "the commit to compare to")
	flag.StringVar(&s.cache, "cache", filepath.Join(cache, "compare-conversions"), "directory for archives and results, which are used again")
	flag.StringVar(&s.keep, "keep", "", "directory to write the BUILD files of both versions to, such as for diff -r")
	flag.IntVar(&s.parallel, "parallel", 3, "how many small projects to convert at the same time")
	flag.IntVar(&s.maximum, "max", 10, "how many items to show of each difference")
	flag.Parse()
	s.projects = flag.Args()
	if err := run(s); err != nil {
		fmt.Fprintln(os.Stderr, "compare-conversions:", err)
		if errors.Is(err, errRegressions) {
			os.Exit(1)
		}
		os.Exit(2)
	}
}
