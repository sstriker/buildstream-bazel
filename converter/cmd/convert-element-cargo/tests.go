package main

import (
	"maps"
	"os"
	"slices"

	"github.com/pelletier/go-toml/v2"

	"github.com/sstriker/buildstream-bazel/converter/ir"
)

// findTested looks for the library or program that a test is part of. Rules for tests can refer
// to those instead of having the same sources and dependencies.
func (l *lowerer) findTested() {
	for _, r := range l.rules {
		if r.kind != "rust_test" || slices.Contains(r.unit.Target.Kind, "test") {
			continue
		}
		for _, other := range l.rules {
			if l.isPartOf(r, other) {
				r.tested = other
				r.crateDeps = l.without(r.crateDeps, other.crateDeps)
				r.macros = l.without(r.macros, other.macros)
				break
			}
		}
	}
}

// isPartOf returns whether a test has the code of another rule. Its dependencies may differ,
// as those that are only for tests can enable features.
func (l *lowerer) isPartOf(test, other *rule) bool {
	return slices.Contains([]string{"rust_binary", "rust_library", "rust_proc_macro"}, other.kind) &&
		other.unit.PackageID == test.unit.PackageID &&
		other.unit.Target.SrcPath == test.unit.Target.SrcPath &&
		other.unit.Target.Name == test.unit.Target.Name &&
		slices.Equal(other.unit.Features, test.unit.Features) &&
		len(l.without(other.crateDeps, test.crateDeps)) == 0 &&
		len(l.without(other.macros, test.macros)) == 0 &&
		maps.Equal(l.rulesOf(other.scripts), l.rulesOf(test.scripts))
}

func (l *lowerer) rulesOf(units []int) map[*rule]bool {
	result := map[*rule]bool{}
	for _, i := range units {
		result[l.byUnit[i]] = true
	}
	return result
}

// without returns the dependencies that others don't have.
func (l *lowerer) without(dependencies, others []dependency) []dependency {
	var result []dependency
	for _, d := range dependencies {
		if !slices.ContainsFunc(others, func(other dependency) bool {
			return l.byUnit[other.Index] == l.byUnit[d.Index] && other.ExternCrateName == d.ExternCrateName
		}) {
			result = append(result, d)
		}
	}
	return result
}

func (l *lowerer) testNames(r *rule) []string {
	name := r.unit.Target.Name
	switch {
	case slices.Contains(r.unit.Target.Kind, "test"):
		return []string{name, name + "_test"}
	case !slices.Contains(r.unit.Target.Kind, "bin"):
		name = r.pkg.Name
	}
	return []string{name + "_test", name + "_unit_test"}
}

// addTestAttributes adds what only tests have. They can read files of the package, and get the
// paths of its programs while they compile.
func (l *lowerer) addTestAttributes(r *rule, attrs attributes, files *ir.NativeGlob, environment map[string]string) {
	if r.tested != nil {
		attrs.str("crate", l.label(r, r.tested))
		clear(environment)
	}
	var programs []string
	for _, i := range r.programs {
		label := l.label(r, l.byUnit[i])
		programs = append(programs, label)
		environment["CARGO_BIN_EXE_"+l.graph.Units[i].Target.Name] = "$(rootpath " + label + ")"
	}
	attrs.spec.Attrs = append(attrs.spec.Attrs, ir.NativeAttr{Name: "data", Glob: files, List: programs})
	if !hasHarness(r) {
		attrs.spec.Attrs = append(attrs.spec.Attrs, ir.NativeAttr{Name: "use_libtest_harness", Ident: "False"})
	}
}

// hasHarness returns whether the compiler adds a main function to a test. Cargo only says so in
// its own arguments to the compiler.
func hasHarness(r *rule) bool {
	type target struct {
		Name    string `toml:"name"`
		Harness *bool  `toml:"harness"`
	}
	var manifest struct {
		Lib  target   `toml:"lib"`
		Bin  []target `toml:"bin"`
		Test []target `toml:"test"`
	}
	body, err := os.ReadFile(r.pkg.ManifestPath)
	if err != nil || toml.Unmarshal(body, &manifest) != nil {
		return true
	}
	targets := manifest.Test
	switch {
	case slices.Contains(r.unit.Target.Kind, "bin"):
		targets = manifest.Bin
	case !slices.Contains(r.unit.Target.Kind, "test"):
		return manifest.Lib.Harness == nil || *manifest.Lib.Harness
	}
	for _, t := range targets {
		if t.Name == r.unit.Target.Name && t.Harness != nil {
			return *t.Harness
		}
	}
	return true
}
