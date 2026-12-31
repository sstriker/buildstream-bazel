package gitstandin

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	hexadecimal = regexp.MustCompile(`^[0-9a-f]{4,64}$`)
	// The commit itself, or that of a tag.
	itself = regexp.MustCompile(`(?:\^0|~0|\^\{\}|\^\{commit\})$`)
	syntax = regexp.MustCompile(`\.\.|[\^~:{}*?\[\\ ]|@$`)
)

// resolve returns the commit that a name refers to, and the hash of the object,
// which is another one for annotated tags. The commit is nil if there is none.
func (r *Repository) resolve(name string) (*Commit, string, error) {
	base := itself.ReplaceAllString(name, "")
	if base == "HEAD" || base == "@" {
		return r.Commits[0], r.Commits[0].Hash, nil
	}
	if syntax.MatchString(base) {
		return nil, "", unanswered("there is no answer for the revision %s", name)
	}
	short := strings.TrimPrefix(strings.TrimPrefix(base, "refs/"), "tags/")
	for _, tag := range r.Tags {
		if tag.Name != short {
			continue
		}
		object := tag.Object
		if base != name {
			object = tag.Commit
		}
		return r.commit(tag.Commit), object, nil
	}
	if !hexadecimal.MatchString(base) {
		return nil, "", nil
	}
	for _, commit := range r.Commits {
		if strings.HasPrefix(commit.Hash, base) {
			return commit, commit.Hash, nil
		}
	}
	for _, tag := range r.Tags {
		if tag.Annotated && strings.HasPrefix(tag.Object, base) {
			return r.commit(tag.Commit), tag.Object, nil
		}
	}
	// It can be one of an object of which this has no description.
	return nil, "", unanswered("there is no description of %s", name)
}

func (r *Repository) commit(hash string) *Commit {
	for _, commit := range r.Commits {
		if commit.Hash == hash {
			return commit
		}
	}
	return nil
}

func unknownRevision(name string) error {
	return fatal("ambiguous argument '%s': unknown revision or path not in the working tree.", name)
}

// abbreviate returns the hash with at least a number of digits. The default is
// negative.
func (c *Commit) abbreviate(digits int) string {
	if digits < 0 {
		return c.Short
	}
	return c.Hash[:min(max(digits, len(c.Shortest)), len(c.Hash))]
}

// reachable returns a commit and all that precede it.
func (r *Repository) reachable(from *Commit) map[string]bool {
	byHash := map[string]*Commit{}
	for _, commit := range r.Commits {
		byHash[commit.Hash] = commit
	}
	result, queue := map[string]bool{}, []*Commit{from}
	for len(queue) > 0 {
		commit := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if commit == nil || result[commit.Hash] {
			continue
		}
		result[commit.Hash] = true
		for _, parent := range commit.Parents {
			queue = append(queue, byHash[parent])
		}
	}
	return result
}

// revisions returns the commits that arguments such as A..B refer to.
func (r *Repository) revisions(names []string) ([]*Commit, error) {
	if len(names) == 0 {
		names = []string{"HEAD"}
	}
	included, excluded := map[string]bool{}, map[string]bool{}
	add := func(set map[string]bool, name string) error {
		commit, _, err := r.resolve(cmp.Or(name, "HEAD"))
		if err == nil && commit == nil {
			err = unknownRevision(name)
		}
		if err != nil {
			return err
		}
		for hash := range r.reachable(commit) {
			set[hash] = true
		}
		return nil
	}
	for _, name := range names {
		from, to, isRange := strings.Cut(name, "..")
		var err error
		switch {
		case isRange:
			if err = add(excluded, from); err == nil {
				err = add(included, to)
			}
		case strings.HasPrefix(name, "^"):
			err = add(excluded, name[1:])
		default:
			err = add(included, name)
		}
		if err != nil {
			return nil, err
		}
	}
	var result []*Commit
	for _, commit := range r.Commits {
		if included[commit.Hash] && !excluded[commit.Hash] {
			result = append(result, commit)
		}
	}
	return result, nil
}

func (c *call) listRevisions() (string, error) {
	p, err := options{flags: "--count --first-parent --no-merges", values: "--max-count= -n="}.parse(c.arguments)
	if err != nil {
		return "", err
	}
	if len(p.positional) == 0 || p.hasPaths && len(p.paths) > 0 {
		return "", unanswered("there is no answer for these arguments of git rev-list")
	}
	r, err := c.repository()
	if err != nil {
		return "", err
	}
	commits, err := r.revisions(p.positional)
	if err != nil {
		return "", err
	}
	if commits, err = limit(commits, p); err != nil {
		return "", err
	}
	if p.flag("--count") {
		return fmt.Sprintln(len(commits)), nil
	}
	var result strings.Builder
	for _, commit := range commits {
		result.WriteString(commit.Hash + "\n")
	}
	return result.String(), nil
}

func limit(commits []*Commit, p *parsed) ([]*Commit, error) {
	if p.flag("--first-parent", "--no-merges") && slices.ContainsFunc(commits, func(c *Commit) bool { return len(c.Parents) > 1 }) {
		return nil, unanswered("some commits are merges")
	}
	text, ok := p.value("--max-count", "-n")
	if !ok {
		return commits, nil
	}
	count, err := strconv.Atoi(text)
	if err != nil || count < 0 {
		return nil, unanswered("there is no answer for a maximum of %s", text)
	}
	return commits[:min(count, len(commits))], nil
}

// describe is git describe.
func (c *call) describe() (string, error) {
	p, err := options{
		flags:  "--tags --always --dirty --broken --long --abbrev --no-abbrev --exact-match",
		values: "--abbrev --match= --exclude= --dirty --broken --candidates=",
	}.parse(c.arguments)
	if err != nil {
		return "", err
	}
	if len(p.positional) > 1 || p.hasPaths {
		return "", unanswered("git describe has several arguments")
	}
	r, err := c.repository()
	if err != nil {
		return "", err
	}
	commit := r.Commits[0]
	if len(p.positional) == 1 {
		if commit, _, err = r.resolve(p.positional[0]); err != nil {
			return "", err
		}
		if commit == nil {
			return "", fatal("Not a valid object name %s", p.positional[0])
		}
	}
	digits := -1
	if text, ok := p.value("--abbrev"); ok {
		if digits, err = strconv.Atoi(text); err != nil {
			return "", unanswered("there is no answer for --abbrev=%s", text)
		}
	}
	if p.flag("--no-abbrev") {
		digits = 0
	}
	tag, distance, err := r.nearest(commit, p)
	if err != nil {
		return "", err
	}
	exact := p.flag("--exact-match")
	if count, _ := p.value("--candidates"); count == "0" {
		exact = true
	}
	switch {
	case tag == nil || exact && distance > 0:
		if p.flag("--always") {
			if digits == 0 {
				return commit.Hash + "\n", nil
			}
			return commit.abbreviate(digits) + "\n", nil
		}
		return "", fatal("No tags can describe '%s'.", commit.Hash)
	case digits == 0 || distance == 0 && !p.flag("--long"):
		return tag.Name + "\n", nil
	}
	return fmt.Sprintf("%s-%d-g%s\n", tag.Name, distance, commit.abbreviate(digits)), nil
}

// nearest returns the tag that describes a commit, with how many commits it
// lacks. That is the one that lacks the fewest.
func (r *Repository) nearest(commit *Commit, p *parsed) (*Tag, int, error) {
	matches, err := wildcards(p.values["--match"])
	if err != nil {
		return nil, 0, err
	}
	excluded, err := wildcards(p.values["--exclude"])
	if err != nil {
		return nil, 0, err
	}
	type candidate struct {
		tag      *Tag
		distance int
	}
	var candidates []candidate
	reachable := r.reachable(commit)
	for i := range r.Tags {
		tag := &r.Tags[i]
		if !tag.Annotated && !p.flag("--tags") || len(p.values["--match"]) > 0 && !matches(tag.Name) ||
			excluded(tag.Name) || !reachable[tag.Commit] {
			continue
		}
		candidates = append(candidates, candidate{tag, len(reachable) - len(r.reachable(r.commit(tag.Commit)))})
	}
	if len(candidates) == 0 {
		return nil, 0, nil
	}
	order := func(a, b candidate) int {
		annotated := func(c candidate) int {
			if c.tag.Annotated {
				return 0
			}
			return 1
		}
		return cmp.Or(
			cmp.Compare(a.distance, b.distance), cmp.Compare(annotated(a), annotated(b)), cmp.Compare(b.tag.Time, a.tag.Time))
	}
	slices.SortStableFunc(candidates, order)
	if len(candidates) > 1 && order(candidates[0], candidates[1]) == 0 {
		return nil, 0, unanswered("%s and %s describe the commit equally well", candidates[0].tag.Name, candidates[1].tag.Name)
	}
	return candidates[0].tag, candidates[0].distance, nil
}

// parseRevisions is git rev-parse. That handles its arguments in order.
func (c *call) parseRevisions() (string, error) {
	if c.cannot != nil {
		return "", c.cannot
	}
	var result strings.Builder
	state := &revisionParser{call: c, digits: -1}
	for _, argument := range c.arguments {
		output, err := state.next(argument)
		if err != nil {
			return "", err
		}
		result.WriteString(output)
	}
	if state.verify && state.count != 1 {
		return "", state.fail("Needed a single revision")
	}
	return result.String(), nil
}

type revisionParser struct {
	*call
	verify, quiet, short, symbolic bool
	digits, count                  int
}

func (s *revisionParser) fail(format string, arguments ...any) error {
	if s.quiet {
		return &failure{code: 1}
	}
	return fatal(format, arguments...)
}

func (s *revisionParser) next(argument string) (string, error) {
	name, value, _ := strings.Cut(argument, "=")
	switch name {
	case "--verify":
		s.verify = true
	case "-q", "--quiet":
		s.quiet = true
	case "--short":
		// This also implies --verify.
		s.short, s.verify = true, true
		if value != "" {
			digits, err := strconv.Atoi(value)
			if err != nil {
				return "", unanswered("there is no answer for %s", argument)
			}
			s.digits = digits
		}
	case "--abbrev-ref":
		if value != "" {
			return "", unanswered("there is no answer for %s", argument)
		}
		s.symbolic = true
	default:
		if strings.HasPrefix(argument, "-") {
			return s.location(argument)
		}
		return s.revision(argument)
	}
	return "", nil
}

// location answers questions that don't depend on what the repository has.
func (s *revisionParser) location(argument string) (string, error) {
	inside := s.Directory == s.git || strings.HasPrefix(s.Directory, s.git+"/")
	if inside {
		return "", unanswered("the directory is in the repository")
	}
	switch argument {
	case "--git-dir", "--git-common-dir":
		if s.prefix == "" && s.git == s.Directory+"/.git" {
			return ".git\n", nil
		}
		return s.git + "\n", nil
	case "--absolute-git-dir":
		return s.git + "\n", nil
	case "--show-toplevel":
		return s.top + "\n", nil
	case "--show-prefix":
		return s.prefix + "\n", nil
	case "--show-cdup":
		return strings.Repeat("../", strings.Count(s.prefix, "/")) + "\n", nil
	case "--is-inside-work-tree":
		return "true\n", nil
	case "--is-inside-git-dir", "--is-bare-repository":
		return "false\n", nil
	case "--is-shallow-repository":
		r, err := s.repository()
		if err != nil {
			return "", err
		}
		return fmt.Sprintln(r.Shallow), nil
	}
	return "", unanswered("there is no answer to git rev-parse %s", argument)
}

func (s *revisionParser) revision(name string) (string, error) {
	r, err := s.repository()
	if err != nil {
		return "", err
	}
	s.count++
	commit, object, err := r.resolve(name)
	switch {
	case err != nil:
		return "", err
	case object == "" && s.verify:
		return "", s.fail("Needed a single revision")
	case object == "":
		return "", &failure{code: 128, message: unknownRevision(name).Error(), output: name + "\n"}
	case s.symbolic && name == "HEAD":
		return "HEAD\n", nil
	case s.symbolic:
		return "", unanswered("there is no answer to git rev-parse --abbrev-ref %s", name)
	case s.short && (commit == nil || object != commit.Hash):
		return "", unanswered("there is no short name of the tag %s", name)
	case s.short:
		return commit.abbreviate(s.digits) + "\n", nil
	}
	return object + "\n", nil
}
