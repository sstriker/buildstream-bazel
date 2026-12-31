package dryrun

import (
	"errors"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestLinkerPatterns(t *testing.T) {
	names := []string{"jq_init", "jv_free", "xjq_init", "pkgconf_", "li", "libintl_x", "libasprintf", "lib", "a", "_x", "A1", "jq", "init"}
	for expression, want := range map[string][]string{
		"^jq_":               {"jq_*"},
		"^(jq|jv)_":          {"j[qv]_*"},
		"^j[qv]_":            {"j[qv]_*"},
		"jq_":                {"*jq_*"},
		"^jq_init$":          {"jq_init"},
		"^jq_.*":             {"jq_*"},
		"^[^l]|^l[^i]|^li$":  nil,
		"^([^l]|l[^i]|lib?)": nil,
		".*":                 {"*"},
	} {
		got, err := linkerPatterns(expression)
		if err != nil {
			t.Errorf("%s: %v", expression, err)
			continue
		}
		if want != nil && !slices.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", expression, got, want)
		}
		original := regexp.MustCompile(expression)
		for _, name := range names {
			matches := slices.ContainsFunc(got, func(pattern string) bool {
				// Go has another way to write that a character isn't one of some.
				ok, err := path.Match(strings.ReplaceAll(pattern, "[!", "[^"), name)
				return ok && err == nil
			})
			if matches != original.MatchString(name) {
				t.Errorf("%s: %q differ for %s", expression, got, name)
			}
		}
	}
	for _, expression := range []string{"^a+$", "a^b", "(", "^a{2,}b", "a b"} {
		if got, err := linkerPatterns(expression); !errors.Is(err, errNoPattern) {
			t.Errorf("%s: got %q", expression, got)
		}
	}
}

func TestCompleteScript(t *testing.T) {
	for _, contents := range []string{"{ global:\nlocal: *; };\n", "{ global:\n  local: *; };\n"} {
		if !emptyScript.MatchString(contents) {
			t.Errorf("%q isn't empty", contents)
		}
	}
	if emptyScript.MatchString("{ global:\na;\nlocal: *; };\n") {
		t.Error("a script with a symbol isn't empty")
	}
}
