package bazelidiom

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/bazelbuild/buildtools/build"
)

// These checks are about how sources get compiled. They mostly apply to rules that a
// converter derived from the commands of a build, instead of from a description of it.

// languageRules are rules for other languages, which have sources of their own.
// The exception is a rust_test() for the code of another target.
var languageRules = map[string]bool{
	"py_binary": true, "py_test": true, "rust_binary": true, "rust_library": true,
	"rust_proc_macro": true, "rust_shared_library": true, "rust_static_library": true, "rust_test": true,
}

// auditLanguageRule fires on a rule for another language without sources.
func auditLanguageRule(rule, target string, call *build.CallExpr) []Finding {
	if !languageRules[rule] || attr(call, "srcs") != nil || rule == "rust_test" && attr(call, "crate") != nil {
		return nil
	}
	return []Finding{{rule, target, "empty-srcs", rule + " has no srcs, so it can't be built; the converter should leave it out, or find its sources"}}
}

var modeFlag = regexp.MustCompile(`\A-(O[0-3sz]?|Ofast|Og|g[0-3]?|ggdb[0-3]?)\z`)

// auditModeFlags fires on flags that Bazel's compilation mode is about. As those in
// copts come last, --compilation_mode=dbg has no effect on such a target.
func auditModeFlags(rule, target string, call *build.CallExpr) []Finding {
	flags := flatListContains(call, "copts", modeFlag.MatchString)
	if len(flags) == 0 {
		return nil
	}
	return []Finding{{rule, target, "raw-compilation-mode-flag", strings.Join(flags, " ") + " in copts — overrides --compilation_mode; if all of a project has these, they belong in the toolchain, or --copt"}}
}

// auditIncludePaths fires on flags with the path of an external repository, as opposed
// to includes, local_includes or a dependency. The name of a repository depends on who
// uses it, so the BUILD file only works in one place.
func auditIncludePaths(rule, target string, call *build.CallExpr) []Finding {
	var found []string
	flags := flatListContains(call, "copts", func(string) bool { return true })
	for i, flag := range flags {
		directory := strings.TrimPrefix(flag, "-I")
		if i > 0 && slices.Contains([]string{"-iquote", "-isystem", "-idirafter", "-include", "-I"}, flags[i-1]) {
			directory = flag
		} else if directory == flag {
			continue
		}
		if strings.HasPrefix(strings.TrimPrefix(directory, "$(BINDIR)/"), "external/") {
			found = append(found, directory)
		}
	}
	if len(found) == 0 {
		return nil
	}
	return []Finding{{rule, target, "repository-path-in-copts", fmt.Sprintf("copts have the path of an external repository (%s) — prefer local_includes for directories of the package, and includes of a dependency for others", found[0])}}
}

var compiledExtension = regexp.MustCompile(`\.(c|cc|cpp|cxx|C|s|S|m|mm)\z`)

// auditDuplicates fires on sources that several targets compile in the same way,
// instead of depending on a single cc_library.
func auditDuplicates(file *build.File) []Finding {
	users := map[string][]*build.Rule{}
	for _, rule := range file.Rules("") {
		if kind := rule.Kind(); kind != "cc_library" && kind != "cc_binary" && kind != "cc_test" {
			continue
		}
		flags := ""
		for _, name := range []string{"copts", "local_defines", "defines", "includes", "local_includes", "features", "conlyopts", "cxxopts"} {
			flags += "\x00"
			if value := rule.Attr(name); value != nil {
				flags += build.FormatString(value)
			}
		}
		for _, src := range flatListContains(rule.Call, "srcs", compiledExtension.MatchString) {
			key := src + flags
			users[key] = append(users[key], rule)
		}
	}
	type pair struct{ first, other string }
	counts := map[pair]int{}
	examples := map[pair]string{}
	var order []pair
	keys := make([]string, 0, len(users))
	for key := range users {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		for _, other := range users[key][1:] {
			p := pair{users[key][0].Name(), other.Name()}
			if counts[p]++; counts[p] == 1 {
				order = append(order, p)
				examples[p], _, _ = strings.Cut(key, "\x00")
			}
		}
	}
	var findings []Finding
	for _, p := range order {
		findings = append(findings, Finding{"", p.other, "duplicate-compile", fmt.Sprintf("%d source(s), such as %s, that %s compiles in the same way — prefer a cc_library that both depend on", counts[p], path.Base(examples[p]), p.first)})
	}
	return findings
}

func attr(call *build.CallExpr, name string) build.Expr {
	return (&build.Rule{Call: call}).Attr(name)
}
