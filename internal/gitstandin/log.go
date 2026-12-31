package gitstandin

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

var logOptions = options{
	flags: "-s --no-patch --no-decorate --no-show-signature --no-color --no-notes --no-merges --first-parent --oneline --abbrev-commit " +
		"-1 -2 -3 -4 -5 -6 -7 -8 -9",
	values: "--format --pretty --date= --max-count= -n= --abbrev",
}

func (c *call) log() (string, error) {
	p, err := logOptions.parse(c.arguments)
	if err != nil {
		return "", err
	}
	return c.formatLog(p, false)
}

func (c *call) show() (string, error) {
	p, err := logOptions.parse(c.arguments)
	if err != nil {
		return "", err
	}
	if !p.flag("-s", "--no-patch") {
		return "", unanswered("there is no answer for what a commit changed")
	}
	if len(p.positional) > 1 || strings.Contains(strings.Join(p.positional, ""), "..") {
		return "", unanswered("there is no answer to git show for several commits")
	}
	return c.formatLog(p, true)
}

func (c *call) formatLog(p *parsed, one bool) (string, error) {
	r, err := c.repository()
	if err != nil {
		return "", err
	}
	commits, err := r.logged(c, p)
	if err != nil {
		return "", err
	}
	if one {
		commits = commits[:min(1, len(commits))]
	}
	format, separates, err := logFormat(p)
	if err != nil {
		return "", err
	}
	formatter := &formatter{call: c, digits: -1}
	formatter.date, _ = p.value("--date")
	if text, ok := p.value("--abbrev"); ok {
		if formatter.digits, err = strconv.Atoi(text); err != nil {
			return "", unanswered("there is no answer for --abbrev=%s", text)
		}
	}
	var result strings.Builder
	for i, commit := range commits {
		text, err := formatter.format(commit, format)
		if err != nil {
			return "", err
		}
		if separates && i > 0 {
			result.WriteString("\n")
		}
		result.WriteString(text)
		if !separates && format != "" {
			result.WriteString("\n")
		}
	}
	return result.String(), nil
}

// logged returns the commits that git log would tell about.
func (r *Repository) logged(c *call, p *parsed) ([]*Commit, error) {
	revisions, paths := p.positional, p.paths
	if !p.hasPaths {
		// Without a separator, those that aren't revisions are paths.
		for i, name := range revisions {
			if strings.Contains(name, "..") && exists(absolute(c.Directory, name)) {
				return nil, unanswered("%s can be a revision or a path", name)
			}
			if strings.Contains(name, "..") || strings.HasPrefix(name, "^") {
				continue
			}
			isPath := exists(absolute(c.Directory, name))
			if isPath {
				revisions, paths = revisions[:i], revisions[i:]
				break
			}
		}
	}
	commits, err := r.revisions(revisions)
	if err != nil {
		return nil, err
	}
	if len(paths) > 0 {
		if commits, err = r.touching(c, commits, paths); err != nil {
			return nil, err
		}
	}
	for digit := 1; digit < 10; digit++ {
		if p.flag("-" + strconv.Itoa(digit)) {
			commits = commits[:min(digit, len(commits))]
		}
	}
	return limit(commits, p)
}

// touching returns the commits that changed files. The first one of a
// repository that has no others did so for all of them.
func (r *Repository) touching(c *call, commits []*Commit, paths []string) ([]*Commit, error) {
	if len(r.Commits) > 1 {
		return nil, unanswered("there is no description of what each commit changed")
	}
	selected, err := c.selection(paths)
	if err != nil {
		return nil, err
	}
	for i := range r.Files {
		if selected(&r.Files[i]) {
			return commits, nil
		}
	}
	return nil, nil
}

// logFormat returns the format, and whether newlines go in between of commits.
func logFormat(p *parsed) (string, bool, error) {
	format, ok := p.value("--format", "--pretty")
	if len(p.values["--format"])+len(p.values["--pretty"]) > 1 {
		return "", false, unanswered("there are several formats")
	}
	short := p.flag("--abbrev-commit")
	if p.flag("--oneline") && !ok {
		format, ok, short = "oneline", true, true
	}
	switch {
	case !ok:
		return "", false, unanswered("there is no answer for the default format of git log")
	case format == "oneline" && short:
		return "%h %s", false, nil
	case format == "oneline":
		return "%H %s", false, nil
	case strings.HasPrefix(format, "format:"):
		return format[len("format:"):], true, nil
	case strings.HasPrefix(format, "tformat:"):
		return format[len("tformat:"):], false, nil
	case format == "" || strings.Contains(format, "%"):
		return format, false, nil
	}
	return "", false, unanswered("there is no answer for the format %s", format)
}

// formatter fills in placeholders of a format.
type formatter struct {
	*call
	date   string
	digits int
}

func (f *formatter) format(commit *Commit, format string) (string, error) {
	var result strings.Builder
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			result.WriteByte(format[i])
			continue
		}
		rest := format[i+1:]
		text, length, err := f.placeholder(commit, rest)
		if err != nil {
			return "", err
		}
		result.WriteString(text)
		i += length
	}
	return result.String(), nil
}

// placeholder returns the text for the one that a string starts with, and its length.
func (f *formatter) placeholder(commit *Commit, rest string) (string, int, error) {
	if rest == "" {
		return "", 0, unanswered("the format is incomplete")
	}
	switch rest[0] {
	case '%':
		return "%", 1, nil
	case 'n':
		return "\n", 1, nil
	case 'x':
		if len(rest) > 2 {
			if value, err := strconv.ParseUint(rest[1:3], 16, 8); err == nil {
				return string([]byte{byte(value)}), 3, nil
			}
		}
	case 'H':
		return commit.Hash, 1, nil
	case 'h':
		return commit.abbreviate(f.digits), 1, nil
	case 'T':
		return commit.Tree, 1, nil
	case 't':
		return commit.ShortTree, 1, nil
	case 'P':
		return strings.Join(commit.Parents, " "), 1, nil
	case 'D':
		return commit.Decoration, 1, nil
	case 'd':
		if commit.Decoration == "" {
			return "", 1, nil
		}
		return " (" + commit.Decoration + ")", 1, nil
	case 's':
		return commit.Subject, 1, nil
	case 'b':
		return commit.Body, 1, nil
	case 'B':
		return commit.Message, 1, nil
	case 'a', 'c':
		if len(rest) > 1 {
			person := commit.Author
			if rest[0] == 'c' {
				person = commit.Committer
			}
			text, err := f.person(person, rest[1])
			return text, 2, err
		}
	}
	return "", 0, unanswered("there is no answer for the placeholder %%%s", rest[:min(2, len(rest))])
}

func (f *formatter) person(person Person, field byte) (string, error) {
	switch field {
	case 'n':
		return person.Name, nil
	case 'e':
		return person.Email, nil
	case 'l':
		name, _, _ := strings.Cut(person.Email, "@")
		return name, nil
	case 'd':
		return formatDate(person, f.date)
	}
	modes := map[byte]string{'D': "rfc", 't': "unix", 'i': "iso", 'I': "iso-strict", 's': "short"}
	if mode := modes[field]; mode != "" {
		return formatDate(person, mode)
	}
	return "", unanswered("there is no answer for the placeholder %%a%c", field)
}

// layouts are those of the names that --date accepts, as of the version above.
var layouts = map[string]string{
	"":               "Mon Jan 2 15:04:05 2006 -0700",
	"default":        "Mon Jan 2 15:04:05 2006 -0700",
	"iso":            "2006-01-02 15:04:05 -0700",
	"iso8601":        "2006-01-02 15:04:05 -0700",
	"iso-strict":     "2006-01-02T15:04:05-07:00",
	"iso8601-strict": "2006-01-02T15:04:05-07:00",
	"rfc":            "Mon, 2 Jan 2006 15:04:05 -0700",
	"rfc2822":        "Mon, 2 Jan 2006 15:04:05 -0700",
	"short":          "2006-01-02",
	"local":          "Mon Jan 2 15:04:05 2006",
}

func formatDate(person Person, mode string) (string, error) {
	date, err := person.date()
	if err != nil {
		return "", err
	}
	name, format, hasFormat := strings.Cut(mode, ":")
	if name == "local" {
		date = date.Local()
	} else if strings.HasSuffix(name, "-local") {
		name, date = strings.TrimSuffix(name, "-local"), date.Local()
	}
	switch {
	case hasFormat && name == "format":
		return strftime(date, format)
	case hasFormat:
	case name == "unix":
		return strconv.FormatInt(person.Time, 10), nil
	case name == "raw":
		return fmt.Sprintf("%d %s", person.Time, date.Format("-0700")), nil
	case name == "default" && strings.HasSuffix(mode, "-local"):
		return date.Format(layouts["local"]), nil
	case layouts[name] != "":
		return date.Format(layouts[name]), nil
	}
	return "", unanswered("there is no answer for --date=%s", mode)
}

func (p Person) date() (time.Time, error) {
	zone, err := strconv.Atoi(p.Zone)
	if err != nil {
		return time.Time{}, unanswered("there is no time zone %q", p.Zone)
	}
	// Such as -0330, of which both parts are negative.
	return time.Unix(p.Time, 0).In(time.FixedZone("", (zone/100*60+zone%100)*60)), nil
}

func strftime(date time.Time, format string) (string, error) {
	conversions := map[byte]string{
		'Y': "2006", 'm': "01", 'd': "02", 'H': "15", 'M': "04", 'S': "05", 'y': "06", 'j': "002", 'b': "Jan", 'B': "January",
		'a': "Mon", 'A': "Monday", 'e': "_2", 'z': "-0700", 'F': "2006-01-02", 'T': "15:04:05", 'I': "03", 'p': "PM",
	}
	var result strings.Builder
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			result.WriteByte(format[i])
			continue
		}
		i++
		if i == len(format) {
			return "", unanswered("the format of the date is incomplete")
		}
		switch layout := conversions[format[i]]; {
		case format[i] == '%':
			result.WriteByte('%')
		case format[i] == 's':
			result.WriteString(strconv.FormatInt(date.Unix(), 10))
		case layout != "":
			result.WriteString(date.Format(layout))
		default:
			return "", unanswered("there is no answer for %%%c in a date", format[i])
		}
	}
	return result.String(), nil
}
