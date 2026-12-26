package tracenorm

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

func execLine(cwd string, argv ...string) string {
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = `"` + quoteStrace(a) + `"`
	}
	return fmt.Sprintf(`cwd:"%s"  execve("/usr/bin/%s", [%s], 0x0) = 0`, cwd, argv[0], strings.Join(quoted, ", "))
}

// interleave merges jobs the way that running them in parallel does: the order
// of the commands of each of them remains the same.
func interleave(r *rand.Rand, jobs [][]string) []string {
	jobs = slices.Clone(jobs)
	var lines []string
	for len(jobs) > 0 {
		i := r.IntN(len(jobs))
		lines = append(lines, jobs[i][0])
		if jobs[i] = jobs[i][1:]; len(jobs[i]) == 0 {
			jobs = slices.Delete(jobs, i, i+1)
		}
	}
	return lines
}

func TestCanonicalize_SameForAnyInterleaving(t *testing.T) {
	var canonical string
	for seed := range uint64(200) {
		r := rand.New(rand.NewPCG(seed, 0))
		// Every job uses its own temporary files, whose names differ
		// every time.
		var compiles [][]string
		for _, name := range []string{"a", "b", "c", "d", "e"} {
			s, o := fmt.Sprintf("/tmp/cc%06d.s", r.IntN(1000000)), fmt.Sprintf("/tmp/cc%06d.o", r.IntN(1000000))
			compiles = append(compiles, []string{
				execLine("/b", "gcc", "-c", name+".c", "-o", name+".o"),
				execLine("/b", "cc1", name+".c", "-MT", name+".o", "-o", s),
				execLine("/b", "as", "-o", o, s),
				execLine("/b", "objcopy", o, name+".o"),
				fmt.Sprintf(`openat(AT_FDCWD, "/b/%s.c", O_RDONLY) = %d`, name, r.IntN(100)),
				fmt.Sprintf(`openat(AT_FDCWD, "/b/common.h", O_RDONLY) = %d`, r.IntN(100)),
			})
		}
		// With -pipe, both programs start at the same time.
		piped := [][]string{
			{execLine("/b", "cc1", "f.c", "-MT", "f.o", "-dumpbase", "f.c", "-o", "-")},
			{execLine("/b", "as", "-o", "f.o")},
			{execLine("/b", "cc1", "g.c", "-MT", "g.o", "-dumpbase", "g.c", "-o", "-")},
			{execLine("/b", "as", "-o", "g.o")},
		}
		lines := slices.Concat(
			interleave(r, slices.Concat(compiles, piped)),
			interleave(r, [][]string{
				{execLine("/b", "rm", "-f", "libx.a"), execLine("/b", "ar", "cr", "libx.a", "a.o", "b.o"), execLine("/b", "ranlib", "libx.a")},
				{execLine("/b", "gcc", "-o", "prog", "c.o", "d.o")},
			}),
		)
		got := string(CanonicalizeBytesWith([]byte(strings.Join(lines, "\n")+"\n"), Options{SourceRoot: "/b"}))
		if canonical == "" {
			canonical = got
		} else if got != canonical {
			t.Fatalf("seed %d differs\nwant:\n%s\ngot:\n%s", seed, canonical, got)
		}
	}
	if n := strings.Count(canonical, "common.h"); n != 1 {
		t.Errorf("got %d lines for reading the same file, want 1\n%s", n, canonical)
	}
}

func TestOrderLines_KeepsOrderOfCommandsThatUseTheSameFile(t *testing.T) {
	for name, lines := range map[string][]string{
		"archive that gets created again": {
			execLine("/b", "gcc", "-c", "z.c"),
			execLine("/b", "ar", "cr", "lib.a", "z.o"),
			execLine("/b", "gcc", "-o", "1", "main.o", "lib.a"),
			execLine("/b", "rm", "-f", "/b/lib.a"),
			execLine("/b", "ar", "cr", "lib.a", "y.o"),
			execLine("/b", "gcc", "-o", "0", "main.o", "./lib.a"),
		},
		"object that gets copied": {
			execLine("/b", "gcc", "-c", "z.c", "-o", "z.o"),
			execLine("/b", "mv", "z.o", ".libs/z.o"),
			execLine("/b", "gcc", "-c", "z.c", "-o", "z.o"),
			execLine("/b/.libs", "ar", "cr", "lib.a", "z.o"),
		},
		"object that gets moved to a directory": {
			execLine("/b", "gcc", "-c", "z.c", "-o", "z.o"),
			execLine("/b", "mv", "z.o", "objects"),
			execLine("/b", "ar", "cr", "lib.a", "objects/z.o"),
		},
		"archive that gets extracted": {
			execLine("/b", "gcc", "-c", "z.c"),
			execLine("/b", "ar", "cr", "z.a", "z.o"),
			execLine("/b/x", "ar", "x", "/b/z.a"),
			execLine("/b", "ar", "cr", "lib.a", "x/z.o"),
		},
		"header that gets precompiled": {
			execLine("/b", "gcc", "-o", "z/all.h.gch", "all.h"),
			execLine("/b", "gcc", "-I", "z", "-include", "all.h", "-c", "a.c"),
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := orderLines(lines); !slices.Equal(got, lines) {
				t.Errorf("order changed\nwant:\n%s\ngot:\n%s", strings.Join(lines, "\n"), strings.Join(got, "\n"))
			}
		})
	}
}

func TestCanonicalize_RandomNames(t *testing.T) {
	line := func(names ...any) string {
		return fmt.Sprintf(`execve("/bin/x", ["x", "/tmp/cg%s/dummy.c", "conf%d.file", "conf%d", "CMakeScratch/TryCompile-%s/a.c", "cmTC_%s", "CMakeCache.txt.tmp%s", "/tmp/tmpfile%s", "./conf%s/subs.awk", "/tmp/am4t%s/traces.0t", "cmTC_%s_loc", "conf%d*"], 0x0) = 0`+"\n", names...)
	}
	first := CanonicalizeBytes([]byte(line("BrNaEb", 3164, 3164, "0haVgP", "0f3ab", "95550", "4n5d9r", "HFth3u", "tEey0h", "c0683", 15713)), nil)
	second := CanonicalizeBytes([]byte(line("DN4koa", 29, 29, "1VF7CG", "77777", "de317", "5uPd3W", "HVEaDn", "Gdn778", "935b6", 16126)), nil)
	if string(first) != string(second) {
		t.Errorf("names differ\n%s%s", first, second)
	}
	if again := CanonicalizeBytes(first, nil); string(again) != string(first) {
		t.Errorf("not idempotent\n%s%s", first, again)
	}
	remove := `execve("/bin/rm", ["rm", "-fr", "./conf%s"], 0x0) = 0` + "\n" + `openat(AT_FDCWD, "/b/conf%[1]s", O_RDONLY|O_DIRECTORY) = 3` + "\n"
	canonical := func(name string) string {
		return string(CanonicalizeBytesWith(fmt.Appendf(nil, remove, name), Options{SourceRoot: "/b"}))
	}
	if first, second := canonical("sjvqnF"), canonical("61zLYm"); first != second {
		t.Errorf("names differ\n%s%s", first, second)
	}
	// Names of sources that are alike.
	kept := `execve("/bin/cc", ["cc", "-c", "conf2.c", "/b/configfile/parse.c", "/tmp/cache.c"], 0x0) = 0` + "\n"
	if got := string(CanonicalizeBytes([]byte(kept), nil)); got != kept {
		t.Errorf("got %s, want %s", got, kept)
	}
}
