// Package gitstandin answers what builds ask git, given a description of a
// repository instead of the repository itself.
//
// Builds mostly ask for a version, by way of tags, or for the commit and its
// date. The answers to these don't need any objects. As the sources of a build
// are what the commit has, there are never any changes to tell about.
//
// Whatever this doesn't know the answer to is an error, never a guess. See
// Unanswered.
package gitstandin

import (
	"bytes"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
)

// Repository describes a repository of which a commit is checked out.
type Repository struct {
	// Commits has all that the repository has, in the order of git log. The
	// first one is HEAD.
	Commits []*Commit `json:"commits"`
	Tags    []Tag     `json:"tags"`
	Files   []File    `json:"files"`
	// Directories has the attributes of those that .gitattributes sets any for.
	Directories map[string]map[string]string `json:"directories,omitempty"`
	Shallow     bool                         `json:"shallow"`
}

// Commit is a commit, with strings the way that git log formats them.
type Commit struct {
	Hash    string   `json:"hash"`
	Tree    string   `json:"tree"`
	Parents []string `json:"parents,omitempty"`
	// Short is the hash with the default length, which depends on how many
	// objects there are. Shortest is the shortest one that git allows.
	Short      string `json:"short"`
	ShortTree  string `json:"shortTree"`
	Shortest   string `json:"shortest"`
	Decoration string `json:"decoration,omitempty"`
	Author     Person `json:"author"`
	Committer  Person `json:"committer"`
	Subject    string `json:"subject"`
	Body       string `json:"body,omitempty"`
	Message    string `json:"message"`
}

// Person is who did something, and when.
type Person struct {
	Name  string `json:"name"`
	Email string `json:"email"`
	Time  int64  `json:"time"`
	Zone  string `json:"zone"`
}

// Tag is a tag of a commit. Object is its own hash if it is annotated.
type Tag struct {
	Name      string `json:"name"`
	Commit    string `json:"commit"`
	Object    string `json:"object"`
	Annotated bool   `json:"annotated"`
	Time      int64  `json:"time"`
}

// File is one that the commit has.
type File struct {
	Path string `json:"path"`
	Mode string `json:"mode"`
	Hash string `json:"hash"`
	// Attributes are those that .gitattributes sets.
	Attributes map[string]string `json:"attributes,omitempty"`
}

// commitFields is the format for git log. No field can contain a zero.
var commitFields = []string{
	"%H", "%T", "%P", "%h", "%D", "%an", "%ae", "%ad", "%cn", "%ce", "%cd", "%s", "%b", "%B", "%t",
}

type runner func(input []byte, arguments ...string) ([]byte, error)

// Describe has the actual git describe the repository of a checkout.
func Describe(checkout string) (*Repository, error) {
	run := func(input []byte, arguments ...string) ([]byte, error) {
		// The owner may differ, and settings of the user shouldn't matter.
		command := exec.Command("git", append([]string{"-c", "safe.directory=*", "-c", "log.showSignature=false"}, arguments...)...)
		command.Dir = checkout
		command.Stdin = bytes.NewReader(input)
		var message bytes.Buffer
		command.Stderr = &message
		output, err := command.Output()
		if err != nil {
			return nil, fmt.Errorf("git %s: %w\n%s", arguments[0], err, message.Bytes())
		}
		return output, nil
	}
	result := &Repository{}
	for _, step := range []func(runner) error{result.readCommits, result.readTags, result.readFiles, result.readAttributes} {
		if err := step(run); err != nil {
			return nil, err
		}
	}
	shallow, err := run(nil, "rev-parse", "--is-shallow-repository")
	result.Shallow = strings.TrimSpace(string(shallow)) == "true"
	return result, err
}

func (r *Repository) readCommits(run runner) error {
	output, err := run(nil, "log", "-z", "--date=raw", "--format=tformat:"+strings.Join(commitFields, "%x00"))
	if err != nil {
		return err
	}
	shortest, err := run(nil, "log", "--abbrev=4", "--format=%h")
	if err != nil {
		return err
	}
	lines := strings.Fields(string(shortest))
	fields := split(output)
	if len(fields) != len(lines)*len(commitFields) {
		return fmt.Errorf("git log has %d fields for %d commits", len(fields), len(lines))
	}
	for i, f := range slices.Collect(slices.Chunk(fields, len(commitFields))) {
		commit := &Commit{
			Hash: f[0], Tree: f[1], Parents: strings.Fields(f[2]), Short: f[3], Shortest: lines[i], Decoration: f[4],
			Subject: f[11], Body: f[12], Message: f[13], ShortTree: f[14],
		}
		if commit.Author, err = person(f[5:8]); err != nil {
			return err
		}
		if commit.Committer, err = person(f[8:11]); err != nil {
			return err
		}
		r.Commits = append(r.Commits, commit)
	}
	return nil
}

func person(fields []string) (Person, error) {
	seconds, zone, _ := strings.Cut(fields[2], " ")
	time, err := strconv.ParseInt(seconds, 10, 64)
	return Person{Name: fields[0], Email: fields[1], Time: time, Zone: zone}, err
}

func (r *Repository) readTags(run runner) error {
	output, err := run(nil, "for-each-ref", "refs/tags",
		"--format=%(refname:strip=2)%09%(objecttype)%09%(objectname)%09%(*objecttype)%09%(*objectname)%09%(taggerdate:unix)")
	if err != nil {
		return err
	}
	for _, line := range strings.Split(strings.TrimSuffix(string(output), "\n"), "\n") {
		f := strings.Split(line, "\t")
		switch {
		case len(f) != 6:
		case f[1] == "commit":
			r.Tags = append(r.Tags, Tag{Name: f[0], Commit: f[2], Object: f[2]})
		case f[3] == "commit":
			// Old ones can lack a date.
			time, _ := strconv.ParseInt(f[5], 10, 64)
			r.Tags = append(r.Tags, Tag{Name: f[0], Commit: f[4], Object: f[2], Annotated: true, Time: time})
		}
	}
	return nil
}

func (r *Repository) readFiles(run runner) error {
	output, err := run(nil, "ls-files", "-z", "--stage")
	if err != nil {
		return err
	}
	for _, line := range split(output) {
		description, path, _ := strings.Cut(line, "\t")
		f := strings.Fields(description)
		if len(f) != 3 {
			return fmt.Errorf("git ls-files has the line %q", line)
		}
		r.Files = append(r.Files, File{Path: path, Mode: f[0], Hash: f[1]})
	}
	return nil
}

func (r *Repository) readAttributes(run runner) error {
	var names bytes.Buffer
	byName := map[string]*File{}
	for i := range r.Files {
		names.WriteString(r.Files[i].Path + "\x00")
		byName[r.Files[i].Path] = &r.Files[i]
	}
	for name := range r.directories() {
		names.WriteString(name + "\x00")
	}
	output, err := run(names.Bytes(), "check-attr", "-z", "--stdin", "--all")
	if err != nil {
		return err
	}
	for f := range slices.Chunk(split(output), 3) {
		if len(f) != 3 {
			return fmt.Errorf("git check-attr has the fields %q", f)
		}
		file := byName[f[0]]
		if file == nil {
			if r.Directories == nil {
				r.Directories = map[string]map[string]string{}
			}
			if r.Directories[f[0]] == nil {
				r.Directories[f[0]] = map[string]string{}
			}
			r.Directories[f[0]][f[1]] = f[2]
			continue
		}
		if file.Attributes == nil {
			file.Attributes = map[string]string{}
		}
		file.Attributes[f[1]] = f[2]
	}
	return nil
}

// directories returns the names of all of them, with a slash at the end.
func (r *Repository) directories() map[string]bool {
	result := map[string]bool{}
	for i := range r.Files {
		name := r.Files[i].Path
		for end := strings.LastIndex(name, "/"); end >= 0 && !result[name[:end+1]]; end = strings.LastIndex(name[:end], "/") {
			result[name[:end+1]] = true
		}
	}
	return result
}

// split returns strings that a zero terminates.
func split(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
}
