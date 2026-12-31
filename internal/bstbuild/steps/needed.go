package steps

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/narrow"
	"github.com/sstriker/buildstream-bazel/internal/sliceutil"
)

// NeededSources returns an error that tells cmd/update-needed which sources a conversion
// needed, given the output of narrow-sources and those of all attempts. Clients of Bonanza
// don't download files, but do show errors.
func NeededSources(name, narrowed string, attempts []string) error {
	kept, err := readNames(narrowed + "/kept.json")
	if err != nil {
		return err
	}
	others, err := readNames(narrowed + "/narrowed.json")
	if err != nil {
		return err
	}
	needed := slices.Clone(kept)
	for _, directory := range attempts {
		names, err := readNames(directory + "/result/needed_sources.json")
		if err != nil {
			return err
		}
		needed = append(needed, names...)
	}
	patterns := narrow.Patterns(sliceutil.SortedUnique(needed), slices.Concat(kept, others))
	if patterns == nil {
		patterns = []string{}
	}
	data, err := json.Marshal(map[string]any{"sources": map[string][]string{name: patterns}})
	if err != nil {
		return err
	}
	return fmt.Errorf("NEEDED<%s>", data)
}
