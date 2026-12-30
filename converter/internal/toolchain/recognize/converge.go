package recognize

import (
	"cmp"
	"fmt"
	"iter"
	"maps"
	"regexp"
	"slices"
	"strings"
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

// Stage is a toolchain that several elements use.
type Stage struct {
	Name string `json:"name"`
	*Toolchain
	// BuiltBy has the names of the toolchains that built this one. It is empty if
	// none did, as for a compiler that a project downloads.
	BuiltBy []string `json:"built_by,omitempty"`
	// Depth is the largest number of toolchains that build each other before this one.
	Depth int `json:"depth"`
	// SameAs is the name of an earlier toolchain that has the same files.
	SameAs string `json:"same_as,omitempty"`
	// Varies is set if the files aren't the same for all elements that use this.
	Varies bool     `json:"varies,omitempty"`
	UsedBy []string `json:"used_by"`
}

// definition identifies a toolchain before anything gets built.
func definition(t *Toolchain) string {
	return fmt.Sprintf("%q", [][]string{{t.Family, t.Version, t.Target, t.ExecCPU, t.TargetCPU, t.Private}, t.Options, t.Providers, t.DriverProviders})
}

// Converge returns the different toolchains among those that elements use, with the
// ones that build others first.
//
// Sources has the elements that others consist of without building anything, such as
// the one that a filter takes files from.
func Converge(uses map[string][]*Toolchain, sources map[string][]string) ([]*Stage, error) {
	stages, of := map[string]*Stage{}, map[string][]*Stage{}
	for _, element := range slices.Sorted(maps.Keys(uses)) {
		for _, t := range uses[element] {
			key := definition(t)
			stage, ok := stages[key]
			if !ok {
				summary := *t
				summary.Files = nil
				stage = &Stage{Toolchain: &summary}
				stages[key] = stage
			}
			stage.Varies = stage.Varies || stage.Digest != t.Digest
			stage.UsedBy = append(stage.UsedBy, element)
			of[element] = append(of[element], stage)
		}
	}
	builders := map[*Stage][]*Stage{}
	for _, stage := range stages {
		builders[stage] = builtBy(stage, of, sources)
	}
	result := slices.Collect(maps.Values(stages))
	for _, stage := range result {
		var err error
		if stage.Depth, err = depth(stage, builders, nil); err != nil {
			return nil, err
		}
	}
	slices.SortFunc(result, func(a, b *Stage) int {
		return cmp.Or(cmp.Compare(a.Depth, b.Depth), cmp.Compare(definition(a.Toolchain), definition(b.Toolchain)))
	})
	name(result)
	first := map[string]string{}
	for _, stage := range result {
		for _, by := range builders[stage] {
			stage.BuiltBy = append(stage.BuiltBy, by.Name)
		}
		slices.Sort(stage.BuiltBy)
		if stage.Varies {
			continue
		}
		if same, ok := first[stage.Digest]; ok {
			stage.SameAs = same
		} else {
			first[stage.Digest] = stage.Name
		}
	}
	return result, nil
}

// builtBy returns the toolchains that built the compiler of a stage.
func builtBy(stage *Stage, of map[string][]*Stage, sources map[string][]string) []*Stage {
	var result []*Stage
	seen := map[string]bool{}
	queue := slices.Clone(stage.DriverProviders)
	for len(queue) > 0 {
		element := queue[0]
		queue = queue[1:]
		if seen[element] {
			continue
		}
		seen[element] = true
		by, ok := of[element]
		if !ok {
			queue = append(queue, sources[element]...)
			continue
		}
		for _, stage := range by {
			if !slices.Contains(result, stage) {
				result = append(result, stage)
			}
		}
	}
	return result
}

// depth fails if a toolchain is among those that it needs, given in path.
func depth(stage *Stage, builders map[*Stage][]*Stage, path []*Stage) (int, error) {
	if slices.Contains(path, stage) {
		return 0, fmt.Errorf("the compiler of %s builds itself", strings.Join(stage.DriverProviders, ", "))
	}
	result := 0
	for _, by := range builders[stage] {
		before, err := depth(by, builders, append(slices.Clone(path), stage))
		if err != nil {
			return 0, err
		}
		result = max(result, before+1)
	}
	return result, nil
}

var special = regexp.MustCompile(`[^A-Za-z0-9.+-]+`)

// name names toolchains after what provides these, as versions tend to be equal.
func name(stages []*Stage) {
	count := map[string]int{}
	for _, stage := range stages {
		base := stage.Family + "-" + stage.Version
		if len(stage.DriverProviders) > 0 {
			base = strings.TrimSuffix(stage.DriverProviders[0], ".bst")
		}
		if stage.ExecCPU != stage.TargetCPU {
			base += "_" + stage.TargetCPU
		}
		base = strings.Trim(special.ReplaceAllString(base, "_"), "_")
		count[base]++
		stage.Name = base
		if n := count[base]; n > 1 {
			stage.Name = fmt.Sprintf("%s_%d", base, n)
		}
	}
}
