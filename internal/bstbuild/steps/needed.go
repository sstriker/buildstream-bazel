package steps

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/narrow"
	"github.com/sstriker/buildstream-bazel/internal/sliceutil"
)

// NeededInputs has the outputs of all attempts to convert an element.
type NeededInputs struct {
	Element string `json:"element"`
	// Narrowed is the output of narrow-sources.
	Narrowed string   `json:"narrowed"`
	Attempts []string `json:"attempts"`
	// Configured has those to configure it, likewise after the output of narrow-sources.
	Configured []string `json:"configured"`
	// Times are the files that attempts wrote.
	Times []string `json:"times"`
}

// Needed returns an error that tells cmd/update-needed which sources a conversion needed, and
// which elements it needed the artifacts of. Clients of Bonanza don't download files, but do
// show errors.
func Needed(in *NeededInputs) error {
	name := in.Element
	kept, err := readNames(in.Narrowed + "/kept.json")
	if err != nil {
		return err
	}
	others, err := readNames(in.Narrowed + "/narrowed.json")
	if err != nil {
		return err
	}
	// Attempts also get sources that these don't turn out to need. Having the contents of one
	// repeats the conversion if it gets edited.
	var needed, elements, later []string
	if slices.ContainsFunc(in.Attempts, func(directory string) bool { return artifact.Exists(directory + "/needs_code") }) {
		// The last one doesn't tell, as it had all sources.
		needed = append(needed, kept...)
	}
	for _, directory := range in.Attempts {
		if artifact.Exists(directory + "/final") {
			names, err := readNames(directory + "/built.json")
			if err != nil {
				return err
			}
			elements = append(elements, names...)
			// The last one is that which has the result.
			later = names
		}
		names, err := readNames(directory + "/result/used_sources.json")
		if err != nil {
			return err
		}
		needed = append(needed, names...)
	}
	later, err = in.onlyLater(later)
	if err != nil {
		return err
	}
	toConfigure := []string{}
	for _, directory := range in.Configured {
		for _, file := range []string{"/kept.json", "/result/needed_sources.json"} {
			names, err := readNames(directory + file)
			if err != nil {
				return err
			}
			toConfigure = append(toConfigure, names...)
		}
	}
	patterns := narrow.Patterns(sliceutil.SortedUnique(needed), slices.Concat(kept, others))
	asked, err := repeated(slices.Concat(in.Configured, in.Attempts))
	if err != nil {
		return err
	}
	for _, directory := range in.Configured {
		failure, err := readFailure(directory + "/result")
		if err != nil {
			return err
		}
		if failure != nil {
			asked = append(asked, filepath.Base(directory)+", so each one configures it again: "+failure.Message)
		}
	}
	slow, err := slowest(in.Times)
	if err != nil {
		return err
	}
	data, err := json.Marshal(map[string]any{
		"attempts":          map[string][]string{name: asked},
		"configure_sources": map[string][]string{name: slices.Concat(toConfigure[:0:0], sliceutil.SortedUnique(toConfigure))},
		"needed":            map[string][]string{name: slices.Concat([]string{}, sliceutil.SortedUnique(elements))},
		"needed_later":      map[string][]string{name: slices.Concat([]string{}, later)},
		"times":             map[string][]string{name: slow},
		"sources":           map[string][]string{name: slices.Concat([]string{}, patterns)},
	})
	if err != nil {
		return err
	}
	return fmt.Errorf("NEEDED<%s>", data)
}

// onlyLater returns those of the elements that the last conversion needs which others didn't get:
// attempts to configure the element, and to find out which programs it runs.
func (in *NeededInputs) onlyLater(elements []string) ([]string, error) {
	finals := 0
	for _, directory := range slices.Backward(in.Attempts) {
		if artifact.Exists(directory + "/final") {
			finals++
		}
		if finals < 2 {
			continue
		}
		names, err := readNames(directory + "/built.json")
		if err != nil {
			return nil, err
		}
		elements = slices.DeleteFunc(elements, func(name string) bool { return slices.Contains(names, name) })
	}
	for _, directory := range in.Configured {
		names, err := readNames(directory + "/built.json")
		if err != nil {
			return nil, err
		}
		elements = slices.DeleteFunc(elements, func(name string) bool { return slices.Contains(names, name) })
	}
	return elements, nil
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
		if reason, err := os.ReadFile(directory + "/needs_code"); err == nil {
			asked = []string{"all sources, as it failed without: " + string(reason)}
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
