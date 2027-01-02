// Package compilers finds out which compiler an element builds with.
//
// A sandbox can have several, such as the ones that build each other. The names of
// their programs tell which one to use, and recognize-toolchain asks that one what it
// consists of. The rest of the sandbox can consist of interfaces: what the compiler
// needs has to be built, and nothing else.
package compilers

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
)

// recognizer is the name of the program that asks compilers, which is next to this one.
const recognizer = "recognize-toolchain"

var (
	// driver is like the names in converter/internal/toolchain/recognize, with a prefix
	// that tells what it compiles for.
	driver   = regexp.MustCompile(`\A(?:(.+)-)?(cc|c89|c99|gcc|clang|c\+\+|g\+\+|clang\+\+)(?:-\d[\d.]*)?\z`)
	programs = regexp.MustCompile(`/s?bin\z`)

	// Any compiler needs these to build a program. Each one that isn't known to be needed
	// up front takes another attempt.
	needed = map[string]bool{"as": true, "ld": true, "crt1.o": true, "libc.so": true, "libc.so.6": true}
)

// Compiler is the output.
type Compiler struct {
	// Toolchain is what recognize-toolchain tells, or null if there is no compiler.
	Toolchain json.RawMessage `json:"toolchain"`
	// Others are the elements with compilers that this element doesn't use.
	Others []string `json:"others"`
}

// candidate is a driver in the sandbox.
type candidate struct {
	path, prefix, owner string
	isClang             bool
}

// newCandidate returns false for files that aren't drivers. Target is what the path
// refers to, if it is a link, as names such as cc can refer to any compiler.
func newCandidate(name, target, owner string) (candidate, bool) {
	match := driver.FindStringSubmatch(path.Base(name))
	if match == nil || owner == "" || !programs.MatchString(path.Dir(name)) {
		return candidate{}, false
	}
	isClang := strings.Contains(path.Base(name)+" "+path.Base(target), "clang")
	return candidate{name, match[1], owner, isClang}, true
}

// mentions returns whether the commands of an element, or their environment, have a
// prefix of compilers, such as in --host=x86_64-linux-gnu.
func mentions(element *bstbuild.Element, prefix string) bool {
	// It can be part of a name as well, such as x86_64-linux-gnu-gcc.
	word := regexp.MustCompile(`(?:\A|[^\w.-])` + regexp.QuoteMeta(prefix) + `(?:\z|[^\w.])`)
	return slices.ContainsFunc(element.Commands, word.MatchString) ||
		slices.ContainsFunc(slices.Collect(maps.Values(artifact.Environment(element.Public))), word.MatchString)
}

// among returns the candidates that meet a condition, or all if none do.
func among(candidates []candidate, condition func(candidate) bool) []candidate {
	var result []candidate
	for _, c := range candidates {
		if condition(c) {
			result = append(result, c)
		}
	}
	if len(result) == 0 {
		return candidates
	}
	return result
}

// choose returns the paths of the drivers of the compiler that an element uses, the
// element that these are from, and the ones that have others.
//
// GCC goes before Clang, as the latter is often there for its libraries. Drivers with a
// prefix only count if the element mentions that, unless there is nothing else. If this
// leaves several compilers, the last one that gets built counts: projects that build a
// compiler use it from then on.
func choose(element *bstbuild.Element, candidates []candidate) (drivers []string, owner string, others []string) {
	if len(candidates) == 0 {
		return nil, "", []string{}
	}
	candidates = among(candidates, func(c candidate) bool { return !c.isClang })
	usable := among(candidates, func(c candidate) bool { return c.prefix == "" || mentions(element, c.prefix) })
	owner = slices.MaxFunc(usable, func(a, b candidate) int {
		return slices.Index(element.Order, a.owner) - slices.Index(element.Order, b.owner)
	}).owner
	for _, c := range usable {
		if c.owner == owner {
			drivers = append(drivers, c.path)
		}
	}
	rest := map[string]bool{}
	for _, c := range candidates {
		if c.owner != owner {
			rest[c.owner] = true
		}
	}
	slices.Sort(drivers)
	return drivers, owner, artifact.SortedKeys(rest)
}

// Inspect creates compiler.json for the element of a build. It is a [bstbuild.Kind].
func Inspect(b *bstbuild.Build, result string) (string, error) {
	if err := b.StageDependencies(); err != nil {
		return "", err
	}
	owners, err := b.Owners()
	if err != nil {
		return "", err
	}
	if err := b.TrackNarrowed(owners); err != nil {
		return "", err
	}
	var candidates []candidate
	required := map[string]bool{}
	for _, name := range artifact.SortedKeys(owners) {
		target := "/" + artifact.Follow(b.Stage.Root, name)
		if c, ok := newCandidate(name, target, owners[target]); ok {
			candidates = append(candidates, c)
		}
		if needed[path.Base(name)] {
			required[owners[name]] = true
		}
	}
	drivers, owner, others := choose(b.Element, candidates)
	output := Compiler{Toolchain: json.RawMessage("null"), Others: others}
	if len(drivers) > 0 {
		required[owner] = true
		if err := b.Require(required); err != nil {
			return "", err
		}
		if output.Toolchain, err = recognize(b, drivers, owners); err != nil {
			return "", err
		}
	}
	if err := os.Mkdir(result, 0o755); err != nil {
		return "", err
	}
	return result, writeJSON(result+"/compiler.json", output)
}

// recognize runs the program that asks compilers what they are.
func recognize(b *bstbuild.Build, drivers []string, owners map[string]string) (json.RawMessage, error) {
	// What the compiler consists of is there by now. Libraries of others don't change what it is.
	if err := b.IntegrateBuilt(); err != nil {
		return nil, err
	}
	for _, name := range []string{"/proc", "/dev", "/tmp"} {
		if _, err := b.Stage.Directory(name); err != nil {
			return nil, err
		}
	}
	own, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if err := errors.Join(
		b.AddProgram(filepath.Dir(own)+"/"+recognizer),
		writeJSON(b.Temporary()+"/owners.json", owners),
	); err != nil {
		return nil, err
	}
	command := "/tmp/" + recognizer + " inspect --runnable --owners /tmp/owners.json --out /tmp/toolchains.json"
	for _, name := range drivers {
		command += " " + bstbuild.Quote(name)
	}
	if err := b.RunTracked(command, artifact.Environment(b.Element.Public), "/"); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(b.Temporary() + "/toolchains.json")
	if err != nil {
		return nil, err
	}
	var toolchains []json.RawMessage
	if err := json.Unmarshal(data, &toolchains); err != nil {
		return nil, err
	}
	if len(toolchains) == 0 {
		return json.RawMessage("null"), nil
	}
	// There can be more if options select what it compiles for. The first has none.
	return toolchains[0], nil
}

func writeJSON(name string, value any) error {
	data, err := json.MarshalIndent(value, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(name, append(data, '\n'), 0o644)
}
