package gitstandin

import (
	"bufio"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
)

// submoduleMode is what a commit has for a submodule, instead of files.
const submoduleMode = "160000"

// unquoted are the names that git doesn't quote.
var unquoted = regexp.MustCompile(`^[ !#-\[\]-~]*$`)

// line returns a line with the name of a file, relative to a directory.
func line(prefix, name, start string, zero bool) (string, error) {
	if zero {
		return start + strings.TrimPrefix(name, prefix) + "\x00", nil
	}
	if !unquoted.MatchString(name) {
		return "", unanswered("there is no answer for names like %q", name)
	}
	return start + strings.TrimPrefix(name, prefix) + "\n", nil
}

func (c *call) listFiles() (string, error) {
	p, err := options{flags: "-z -s --stage -c --cached -m --modified -d --deleted --error-unmatch"}.parse(c.arguments)
	if err != nil {
		return "", err
	}
	if p.flag("-m", "--modified", "-d", "--deleted") {
		if p.flag("-c", "--cached", "-s", "--stage", "--error-unmatch") {
			return "", unanswered("there is no answer for this combination of options")
		}
		return "", c.cannot
	}
	r, err := c.repository()
	if err != nil {
		return "", err
	}
	paths := slices.Concat(p.positional, p.paths)
	outside := false
	for _, name := range paths {
		if strings.HasPrefix(name, ":") {
			continue
		}
		outside = outside || path.IsAbs(name) || strings.HasPrefix(path.Join(c.prefix, name)+"/", "../") ||
			c.prefix != "" && !strings.HasPrefix(path.Join(c.prefix, name)+"/", c.prefix)
	}
	if outside {
		return "", unanswered("there is no answer for files outside of the directory")
	}
	if len(paths) == 0 {
		paths = []string{"."}
	}
	var result strings.Builder
	for _, name := range paths {
		if !p.flag("--error-unmatch") {
			break
		}
		// This is about each of them.
		selected, err := c.selection([]string{name})
		if err != nil {
			return "", err
		}
		if !slices.ContainsFunc(r.Files, func(f File) bool { return selected(&f) }) {
			return "", &failure{code: 1, message: fmt.Sprintf("error: pathspec '%s' did not match any file(s) known to git", name)}
		}
	}
	selected, err := c.selection(paths)
	if err != nil {
		return "", err
	}
	for i := range r.Files {
		file := &r.Files[i]
		if !selected(file) {
			continue
		}
		start := ""
		if p.flag("-s", "--stage") {
			start = file.Mode + " " + file.Hash + " 0\t"
		}
		text, err := line(c.prefix, file.Path, start, p.flag("-z"))
		if err != nil {
			return "", err
		}
		result.WriteString(text)
	}
	return result.String(), nil
}

func (c *call) listTree() (string, error) {
	p, err := options{flags: "-r -z --name-only --name-status --full-tree"}.parse(c.arguments)
	if err != nil {
		return "", err
	}
	if !p.flag("-r") || c.prefix != "" || len(p.positional) != 1 || p.hasPaths {
		return "", unanswered("there is no answer for these arguments of git ls-tree")
	}
	if name := strings.TrimSuffix(p.positional[0], ":"); name != "HEAD" {
		return "", unanswered("there is no description of the tree of %s", name)
	}
	r, err := c.repository()
	if err != nil {
		return "", err
	}
	var result strings.Builder
	for i := range r.Files {
		file, start := &r.Files[i], ""
		if !p.flag("--name-only", "--name-status") {
			kind := "blob"
			if file.Mode == submoduleMode {
				kind = "commit"
			}
			start = file.Mode + " " + kind + " " + file.Hash + "\t"
		}
		text, err := line("", file.Path, start, p.flag("-z"))
		if err != nil {
			return "", err
		}
		result.WriteString(text)
	}
	return result.String(), nil
}

func (r *Repository) file(name string) *File {
	for i := range r.Files {
		if r.Files[i].Path == name {
			return &r.Files[i]
		}
	}
	return nil
}

// catFile provides the contents of files of the commit, as long as these are
// there without changes.
func (c *call) catFile() (string, error) {
	p, err := options{flags: "-p"}.parse(c.arguments)
	if err != nil {
		return "", err
	}
	names := p.positional
	if !p.flag("-p") && len(names) == 2 && names[0] == "blob" {
		names = names[1:]
	}
	if len(names) != 1 {
		return "", unanswered("there is no answer for these arguments of git cat-file")
	}
	revision, name, isFile := strings.Cut(names[0], ":")
	if !isFile {
		return "", unanswered("there is no description of the object %s", names[0])
	}
	r, err := c.repository()
	if err != nil {
		return "", err
	}
	if commit, _, err := r.resolve(revision); err != nil || commit != r.Commits[0] {
		return "", unanswered("there is no description of the files of %s", revision)
	}
	file := r.file(name)
	if file == nil {
		if exists(c.top + "/" + name) {
			return "", unanswered("%s is not a file of the commit", name)
		}
		return "", fatal("path '%s' does not exist in '%s'", name, revision)
	}
	data, err := os.ReadFile(c.top + "/" + name)
	hash := sha1.Sum(append(fmt.Appendf(nil, "blob %d\x00", len(data)), data...))
	if err != nil || hex.EncodeToString(hash[:]) != file.Hash {
		return "", unanswered("%s differs from what the commit has", name)
	}
	return string(data), nil
}

func (c *call) checkAttributes() (string, error) {
	p, err := options{flags: "-z --stdin -a --all"}.parse(c.arguments)
	if err != nil {
		return "", err
	}
	all := p.flag("-a", "--all")
	attributes, paths := p.positional, p.paths
	if !p.hasPaths && !p.flag("--stdin") {
		// All but the first one are paths then.
		first := min(1, len(attributes))
		if all {
			first = 0
		}
		attributes, paths = attributes[:first], attributes[first:]
	}
	if all == (len(attributes) > 0) {
		return "", unanswered("there is no answer for these arguments of git check-attr")
	}
	r, err := c.repository()
	if err != nil {
		return "", err
	}
	if p.flag("--stdin") {
		if paths, err = readNames(c.Input, p.flag("-z")); err != nil {
			return "", err
		}
	}
	known := map[string]map[string]string{}
	for name := range r.directories() {
		known[name] = r.Directories[name]
	}
	for i := range r.Files {
		known[r.Files[i].Path] = r.Files[i].Attributes
	}
	var result strings.Builder
	for _, name := range paths {
		full := path.Join(c.prefix, name)
		if strings.HasSuffix(name, "/") {
			full += "/"
		}
		values, ok := known[full]
		if !ok {
			return "", unanswered("there is no description of the attributes of %s", name)
		}
		names := attributes
		if all {
			names = nil
			for attribute := range values {
				names = append(names, attribute)
			}
			// Git has the order of the file.
			if len(names) > 1 {
				return "", unanswered("%s has several attributes", name)
			}
		}
		for _, attribute := range names {
			value, ok := values[attribute]
			if !ok {
				value = "unspecified"
			}
			if p.flag("-z") {
				result.WriteString(name + "\x00" + attribute + "\x00" + value + "\x00")
				continue
			}
			text, err := line("", name, "", false)
			if err != nil {
				return "", err
			}
			result.WriteString(strings.TrimSuffix(text, "\n") + ": " + attribute + ": " + value + "\n")
		}
	}
	return result.String(), nil
}

func readNames(input io.Reader, zero bool) ([]string, error) {
	data, err := io.ReadAll(input)
	if err != nil {
		return nil, err
	}
	if zero {
		return split(data), nil
	}
	if len(data) == 0 {
		return nil, nil
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n"), nil
}

// remove only tells which files would be removed.
func (c *call) remove() (string, error) {
	p, err := options{flags: "-n --dry-run -r -f --force -q --quiet --cached --ignore-unmatch"}.parse(c.arguments)
	if err != nil {
		return "", err
	}
	if !p.flag("-n", "--dry-run") {
		return "", unanswered("git rm changes the repository")
	}
	r, err := c.repository()
	if err != nil {
		return "", err
	}
	var result strings.Builder
	for _, name := range slices.Concat(p.positional, p.paths) {
		selected, err := c.selection([]string{name})
		if err != nil {
			return "", err
		}
		found := false
		for i := range r.Files {
			if !selected(&r.Files[i]) {
				continue
			}
			if r.Files[i].Path != path.Join(c.prefix, name) && !p.flag("-r") {
				return "", unanswered("%s is not the name of a file", name)
			}
			found = true
			if !p.flag("-q", "--quiet") {
				result.WriteString("rm '" + r.Files[i].Path + "'\n")
			}
		}
		if !found && !p.flag("--ignore-unmatch") {
			return "", fatal("pathspec '%s' did not match any files", name)
		}
	}
	return result.String(), nil
}

// submodule has nothing to do for those that BuildStream put in place, which
// are repositories of their own. The others would need a network.
func (c *call) submodule() (string, error) {
	if c.cannot != nil {
		return "", c.cannot
	}
	if len(c.arguments) == 0 {
		return "", unanswered("there is no answer to git submodule")
	}
	p, err := options{flags: "--init --recursive -q --quiet --force -f --checkout --recommend-shallow", values: "--depth= --jobs= -j="}.parse(c.arguments[1:])
	if err != nil {
		return "", err
	}
	switch c.arguments[0] {
	case "init", "sync":
		return "", nil
	case "update":
	default:
		return "", unanswered("there is no answer to git submodule %s", c.arguments[0])
	}
	paths := slices.Concat(p.positional, p.paths)
	for i, name := range paths {
		paths[i] = path.Join(c.prefix, name)
	}
	if len(paths) == 0 {
		r, err := c.repository()
		if err != nil {
			return "", err
		}
		for i := range r.Files {
			if r.Files[i].Mode == submoduleMode {
				paths = append(paths, r.Files[i].Path)
			}
		}
	}
	for _, name := range paths {
		if !exists(path.Join(c.top, name, ".git")) {
			return "", &failure{code: 1, message: fmt.Sprintf("fatal: clone of the submodule '%s' failed, as builds have no network", name)}
		}
	}
	return "", nil
}

// config only knows the settings that repositories tend to have, and can read
// others from a file.
func (c *call) config() (string, error) {
	p, err := options{flags: "--get --local --bool --type=bool", values: "--file= -f="}.parse(c.arguments)
	if err != nil {
		return "", err
	}
	if len(p.positional) != 1 {
		return "", unanswered("there is no answer for these arguments of git config")
	}
	key := p.positional[0]
	section, name := strings.LastIndex(key, "."), strings.Index(key, ".")
	if section < 0 {
		return "", &failure{code: 1, message: "error: key does not contain a section: " + key}
	}
	// Names of subsections are the only part that case matters for.
	key = strings.ToLower(key[:name]) + key[name:section] + strings.ToLower(key[section:])
	values := map[string]string{"core.bare": "false", "core.filemode": "true", "core.repositoryformatversion": "0"}
	if file, ok := p.value("--file", "-f"); ok {
		if values, err = readSettings(absolute(c.Directory, file)); err != nil {
			return "", err
		}
	} else if value, ok := c.settings[strings.ToLower(key)]; ok {
		values[key] = value
	} else if c.cannot != nil {
		values = nil
	}
	if value, ok := values[key]; ok {
		return value + "\n", nil
	}
	return "", &failure{code: 1}
}

var (
	settingsSection = regexp.MustCompile(`^\[([\w.-]+)(?: "([^"\\]*)")?\]$`)
	setting         = regexp.MustCompile(`^([\w-]+)\s*=\s*([^"\\#;]*)$`)
)

// readSettings reads files such as .gitmodules, as long as these are simple.
func readSettings(name string) (map[string]string, error) {
	file, err := os.Open(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, unanswered("failed to read %s: %v", name, err)
	}
	defer file.Close()
	result, section := map[string]string{}, ""
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		text := strings.TrimSpace(scanner.Text())
		if text == "" || text[0] == '#' || text[0] == ';' {
			continue
		}
		if match := settingsSection.FindStringSubmatch(text); match != nil {
			section = strings.ToLower(match[1]) + "."
			if match[2] != "" {
				section += match[2] + "."
			}
			continue
		}
		match := setting.FindStringSubmatch(text)
		if match == nil {
			return nil, unanswered("%s has the line %q", name, text)
		}
		// The last one counts.
		result[section+strings.ToLower(match[1])] = strings.TrimSpace(match[2])
	}
	return result, scanner.Err()
}
