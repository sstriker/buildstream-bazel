package steps

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/narrow"
	"github.com/sstriker/buildstream-bazel/internal/sliceutil"
)

// Needed returns an error that tells cmd/update-needed which sources a conversion needed, and
// which elements it needed the artifacts of, given the output of narrow-sources and those of all
// attempts. Clients of Bonanza don't download files, but do show errors.
func Needed(name, narrowed string, attempts []string) error {
	kept, err := readNames(narrowed + "/kept.json")
	if err != nil {
		return err
	}
	others, err := readNames(narrowed + "/narrowed.json")
	if err != nil {
		return err
	}
	// Attempts also get sources that these don't turn out to need. Having the contents of one
	// repeats the conversion if it gets edited.
	var needed, elements []string
	for _, directory := range attempts {
		if artifact.Exists(directory + "/final") {
			names, err := readNames(directory + "/built.json")
			if err != nil {
				return err
			}
			elements = append(elements, names...)
		}
		names, err := readNames(directory + "/result/used_sources.json")
		if err != nil {
			return err
		}
		needed = append(needed, names...)
	}
	patterns := narrow.Patterns(sliceutil.SortedUnique(needed), slices.Concat(kept, others))
	data, err := json.Marshal(map[string]any{
		"needed":  map[string][]string{name: slices.Concat([]string{}, sliceutil.SortedUnique(elements))},
		"sources": map[string][]string{name: slices.Concat([]string{}, patterns)},
	})
	if err != nil {
		return err
	}
	return fmt.Errorf("NEEDED<%s>", data)
}
