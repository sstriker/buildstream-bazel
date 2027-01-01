package buildgraph

import (
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
)

// set has files by their number, as there are projects with thousands of both targets and
// headers.
type set []uint64

func (s *set) add(i int) {
	for len(*s) <= i/64 {
		*s = append(*s, 0)
	}
	(*s)[i/64] |= 1 << (i % 64)
}

func (s *set) addAll(other set) {
	for len(*s) < len(other) {
		*s = append(*s, 0)
	}
	for i, bits := range other {
		(*s)[i] |= bits
	}
}

func (s *set) has(i int) bool { return i/64 < len(*s) && (*s)[i/64]&(1<<(i%64)) != 0 }

// visibility finds which headers targets make available, and which directories they search
// for these. Code needs both: a dependency can have the header without adding the directory.
type visibility struct {
	graph    *Graph
	numbers  map[string]int
	exported map[string]set
}

func newVisibility(g *Graph) *visibility {
	return &visibility{graph: g, numbers: map[string]int{}, exported: map[string]set{}}
}

func (v *visibility) number(file string) int {
	if _, ok := v.numbers[file]; !ok {
		v.numbers[file] = len(v.numbers)
	}
	return v.numbers[file]
}

// directory returns the number of an include directory.
func (v *visibility) directory(name string) int { return v.number("directory " + clean(name)) }

// exports returns the headers and directories that those that depend on a target get.
func (v *visibility) exports(name string) set {
	if exported, ok := v.exported[name]; ok {
		return exported
	}
	v.exported[name] = nil
	rule := v.graph.Rules[name]
	if rule == nil {
		return nil
	}
	var exported set
	for _, file := range v.graph.Files(name, "hdrs", "textual_hdrs") {
		exported.add(v.number(file))
	}
	for _, directory := range rule.includeDirectories() {
		exported.add(v.directory(directory))
	}
	for _, label := range slices.Concat(rule.Attributes["deps"], rule.Attributes["actual"]) {
		exported.addAll(v.exports(resolve(rule.Package, label)))
	}
	v.exported[name] = exported
	return exported
}

// visible returns the headers and directories that the code of a target gets.
func (v *visibility) visible(name string) set {
	rule := v.graph.Rules[name]
	var visible set
	for _, file := range v.graph.Files(name, "srcs", "hdrs", "textual_hdrs") {
		visible.add(v.number(file))
	}
	for _, directory := range slices.Concat(rule.includeDirectories(), rule.searched()) {
		visible.add(v.directory(directory))
	}
	for _, label := range slices.Concat(rule.Attributes["deps"], rule.Attributes["implementation_deps"]) {
		visible.addAll(v.exports(resolve(rule.Package, label)))
	}
	return visible
}

// include is an #include directive, and what it can refer to in the repository.
type include struct {
	name       string
	candidates []candidate
}

// candidate is a header, and the number of the include directory that has it. That is -1 if
// the compiler always finds the header.
type candidate struct {
	file      string
	directory int
}

// scanner follows the includes of code.
type scanner struct {
	*visibility
	root  string
	files map[string]bool
	// directories are all that any target searches.
	directories []string
	includes    map[string][]include
	found       map[string][]candidate
}

func newScanner(g *Graph, root string, files map[string]bool) *scanner {
	directories := map[string]bool{}
	for _, rule := range g.Rules {
		for _, directory := range slices.Concat(rule.includeDirectories(), rule.searched()) {
			directories[clean(directory)] = true
		}
	}
	return &scanner{
		visibility: newVisibility(g), root: root, files: files,
		directories: slices.Sorted(maps.Keys(directories)), includes: map[string][]include{}, found: map[string][]candidate{},
	}
}

var searchOption = regexp.MustCompile(`\A(?:-I|-iquote|-isystem)?(?:external/[^/]+/)?(elements/.*)\z`)

// searched returns the directories that a target has options of the compiler for.
func (r *Rule) searched() []string {
	var directories []string
	for _, option := range r.Attributes["copts"] {
		if match := searchOption.FindStringSubmatch(option); match != nil {
			directories = append(directories, match[1])
		}
	}
	return directories
}

// scan sets what code of targets includes without depending on it.
func (s *scanner) scan() {
	for name, rule := range s.graph.Rules {
		if rule.isCompiled() {
			s.scanRule(name, rule)
		}
	}
}

func (s *scanner) scanRule(name string, rule *Rule) {
	visible := s.visible(name)
	seen := map[string]bool{}
	var pending []string
	push := func(file string) {
		if !seen[file] {
			seen[file] = true
			pending = append(pending, file)
		}
	}
	for _, file := range s.graph.Files(name, "srcs") {
		if isCode(file) {
			push(file)
		}
	}
	if len(pending) == 0 {
		return
	}
	for i, option := range rule.Attributes["copts"] {
		if option == "-include" && i+1 < len(rule.Attributes["copts"]) {
			push(rule.Attributes["copts"][i+1])
		}
	}
	invisible, unresolved := map[string]bool{}, map[string]bool{}
	for len(pending) > 0 {
		file := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		for _, inc := range s.includesOf(file) {
			if len(inc.candidates) == 0 {
				unresolved[inc.name] = true
				continue
			}
			i := slices.IndexFunc(inc.candidates, func(c candidate) bool {
				return visible.has(s.number(c.file)) && (c.directory < 0 || visible.has(c.directory))
			})
			if i >= 0 {
				push(inc.candidates[i].file)
				continue
			}
			invisible[inc.name] = true
			if first := inc.candidates[0].file; !slices.ContainsFunc(inc.candidates, func(c candidate) bool { return c.file != first }) {
				push(first)
			}
		}
	}
	if len(invisible) > 0 {
		s.graph.Invisible[name] = slices.Sorted(maps.Keys(invisible))
	}
	if len(unresolved) > 0 {
		s.graph.Unresolved[name] = slices.Sorted(maps.Keys(unresolved))
	}
}

var (
	comment          = regexp.MustCompile(`(?s)/\*.*?\*/`)
	includeDirective = regexp.MustCompile(`(?m)^[ \t]*#[ \t]*include[ \t]*(["<])([^">\n]+)[">]`)
)

func (s *scanner) includesOf(file string) []include {
	if result, ok := s.includes[file]; ok {
		return result
	}
	contents := s.graph.Generated[file]
	if s.files[file] {
		// It can be one that isn't readable, like a broken link. Then it has no includes.
		data, _ := os.ReadFile(filepath.Join(s.root, file))
		contents = string(data)
	}
	var result []include
	for _, match := range includeDirective.FindAllStringSubmatch(comment.ReplaceAllString(contents, ""), -1) {
		// Ones without an extension are almost always those of the C++ standard library.
		if path.Ext(match[2]) == "" {
			continue
		}
		var candidates []candidate
		if match[1] == `"` {
			// Bazel searches the root of the repository for these as well.
			for _, header := range []string{path.Join(path.Dir(file), match[2]), path.Clean(match[2])} {
				if s.exists(header) {
					candidates = append(candidates, candidate{header, -1})
				}
			}
		}
		candidates = append(candidates, s.find(match[2])...)
		result = append(result, include{match[2], candidates})
	}
	s.includes[file] = result
	return result
}

func (s *scanner) exists(file string) bool {
	_, isGenerated := s.graph.Generated[file]
	return isGenerated || s.files[file]
}

// find returns the headers with a name in any include directory.
func (s *scanner) find(name string) []candidate {
	if result, ok := s.found[name]; ok {
		return result
	}
	var result []candidate
	for _, directory := range s.directories {
		if file := path.Join(directory, name); s.exists(file) {
			result = append(result, candidate{file, s.directory(directory)})
		}
	}
	s.found[name] = result
	return result
}
