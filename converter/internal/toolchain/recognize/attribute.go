package recognize

import (
	"iter"
	"maps"
	"slices"
)

// Attribute tells which elements a toolchain is from, given the one that provides
// each file.
func (t *Toolchain) Attribute(owners map[string]string) {
	providers, unknown := map[string]bool{}, []string{}
	for _, file := range t.Files {
		if owner, ok := owners[file]; ok {
			providers[owner] = true
		} else {
			unknown = append(unknown, file)
		}
	}
	t.Providers = slices.Sorted(maps.Keys(providers))
	t.DriverProviders = providersOf(owners, maps.Values(t.Drivers))
	t.ProgramProviders = providersOf(owners, maps.Values(t.Programs))
	t.ImplicitProviders = providersOf(owners, slices.Values(t.implicit))
	t.Unknown = unknown
}

// providersOf returns the elements that files are from. What a link refers to counts,
// rather than what has the link.
func providersOf(owners map[string]string, paths iter.Seq[string]) []string {
	result := map[string]bool{}
	for path := range paths {
		if owner, ok := owners[final(clean(path))]; ok {
			result[owner] = true
		}
	}
	return slices.Sorted(maps.Keys(result))
}
