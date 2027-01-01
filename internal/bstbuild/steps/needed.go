package steps

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/narrow"
	"github.com/sstriker/buildstream-bazel/internal/sliceutil"
)

// Needed returns an error that tells cmd/update-needed which sources a conversion needed, and
// which elements it needed the artifacts of, given the output of narrow-sources and those of all
// attempts. Clients of Bonanza don't download files, but do show errors.
//
// Configured has those to configure it, likewise after the output of narrow-sources.
func Needed(name, narrowed string, attempts, configured []string) error {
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
	toConfigure := []string{}
	for _, directory := range configured {
		for _, file := range []string{"/kept.json", "/result/needed_sources.json"} {
			names, err := readNames(directory + file)
			if err != nil {
				return err
			}
			toConfigure = append(toConfigure, names...)
		}
	}
	patterns := narrow.Patterns(sliceutil.SortedUnique(needed), slices.Concat(kept, others))
	asked, err := repeated(slices.Concat(configured, attempts))
	if err != nil {
		return err
	}
	data, err := json.Marshal(map[string]any{
		"attempts":          map[string][]string{name: asked},
		"configure_sources": map[string][]string{name: slices.Concat(toConfigure[:0:0], sliceutil.SortedUnique(toConfigure))},
		"needed":            map[string][]string{name: slices.Concat([]string{}, sliceutil.SortedUnique(elements))},
		"sources":           map[string][]string{name: slices.Concat([]string{}, patterns)},
	})
	if err != nil {
		return err
	}
	return fmt.Errorf("NEEDED<%s>", data)
}

// repeated tells for which attempts it took another one, and some of what these asked for.
func repeated(attempts []string) ([]string, error) {
	result := []string{}
	for _, directory := range attempts {
		var asked []string
		for _, file := range []string{"/built.json", "/result/needed_sources.json", "/result/needed_headers.json"} {
			names, err := readNames(directory + file)
			if err != nil {
				return nil, err
			}
			asked = append(asked, names...)
		}
		if artifact.Exists(directory + "/needs_code") {
			asked = append(asked, "all sources")
		}
		if len(asked) == 0 || artifact.Exists(directory+"/final") {
			continue
		}
		others := ""
		if more := len(asked) - maximumAsked; more > 0 {
			asked, others = asked[:maximumAsked], fmt.Sprintf(" and %d others", more)
		}
		result = append(result, filepath.Base(directory)+": "+strings.Join(asked, " ")+others)
	}
	return result, nil
}

const maximumAsked = 5
