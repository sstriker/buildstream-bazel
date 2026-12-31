package gitstandin

import "strings"

// Most scripts want to know if there are changes, to put that in a version. There
// are none, as what BuildStream does to sources isn't up to who builds them.

func (c *call) noChanges() (string, error) {
	p, err := options{flags: "--quiet --exit-code --name-only --name-status --stat --shortstat --numstat --cached --staged " +
		"--no-ext-diff --ignore-submodules -p -s --no-patch", values: "--ignore-submodules"}.parse(c.arguments)
	if err != nil {
		return "", err
	}
	if !p.hasPaths && len(p.positional) > 1 {
		return "", unanswered("there is no answer for what differs between commits")
	}
	for _, name := range p.positional {
		if name != "HEAD" {
			return "", unanswered("there is no answer for what differs from %s", name)
		}
	}
	return "", c.cannot
}

func (c *call) updateIndex() (string, error) {
	p, err := options{flags: "-q --refresh --really-refresh --unmerged --ignore-missing --ignore-submodules"}.parse(c.arguments)
	if err != nil {
		return "", err
	}
	if len(p.positional)+len(p.paths) > 0 {
		return "", unanswered("git update-index changes the repository")
	}
	return "", c.cannot
}

func (c *call) status() (string, error) {
	p, err := options{
		flags:  "-s --short --porcelain -b --branch -uno -unormal -uall -z --untracked-files",
		values: "--porcelain --untracked-files --ignore-submodules",
	}.parse(c.arguments)
	if err != nil {
		return "", err
	}
	if c.cannot != nil {
		return "", c.cannot
	}
	format, hasFormat := p.value("--porcelain")
	switch {
	case hasFormat && format != "v1" && format != "1":
		return "", unanswered("there is no answer for --porcelain=%s", format)
	case hasFormat || p.flag("-s", "--short", "--porcelain", "-z"):
		if p.flag("-b", "--branch") {
			return "", unanswered("there is no answer for the branch")
		}
		return "", nil
	}
	return "Not currently on any branch.\nnothing to commit, working tree clean\n", nil
}

func (c *call) branch() (string, error) {
	p, err := options{flags: "--show-current --contains --list -l -a --all -r --remotes --no-color"}.parse(c.arguments)
	if err != nil {
		return "", err
	}
	if c.cannot != nil {
		return "", c.cannot
	}
	if len(p.positional) > 0 && !(p.flag("--contains") && p.positional[0] == "HEAD") {
		return "", unanswered("there is no answer for these arguments of git branch")
	}
	if p.flag("--show-current", "-r", "--remotes") {
		return "", nil
	}
	return "* (no branch)\n", nil
}

func (c *call) symbolicReference() (string, error) {
	p, err := options{flags: "-q --quiet --short"}.parse(c.arguments)
	if err != nil {
		return "", err
	}
	if c.cannot != nil {
		return "", c.cannot
	}
	if len(p.positional) != 1 || p.positional[0] != "HEAD" {
		return "", unanswered("there is no answer for these arguments of git symbolic-ref")
	}
	if p.flag("-q", "--quiet") {
		return "", &failure{code: 1}
	}
	return "", fatal("ref HEAD is not a symbolic ref")
}

func (c *call) remote() (string, error) {
	if c.cannot != nil {
		return "", c.cannot
	}
	switch arguments := strings.Join(c.arguments, " "); {
	case arguments == "" || arguments == "-v" || arguments == "show":
		return "", nil
	case len(c.arguments) == 2 && c.arguments[0] == "get-url":
		return "", &failure{code: 2, message: "error: No such remote '" + c.arguments[1] + "'"}
	default:
		return "", unanswered("there is no answer to git remote %s", arguments)
	}
}

func (c *call) tag() (string, error) {
	p, err := options{flags: "-l --list", values: "--points-at="}.parse(c.arguments)
	if err != nil {
		return "", err
	}
	if len(p.positional) > 0 && !p.flag("-l", "--list") {
		return "", unanswered("git tag changes the repository")
	}
	r, err := c.repository()
	if err != nil {
		return "", err
	}
	matches, err := wildcards(p.positional)
	if err != nil {
		return "", err
	}
	var target *Commit
	if name, ok := p.value("--points-at"); ok {
		if target, _, err = r.resolve(name); err != nil {
			return "", err
		}
		if target == nil {
			return "", &failure{code: 129, message: "error: malformed object name " + name}
		}
	}
	var result strings.Builder
	for _, tag := range r.Tags {
		if (len(p.positional) == 0 || matches(tag.Name)) && (target == nil || target.Hash == tag.Commit) {
			result.WriteString(tag.Name + "\n")
		}
	}
	return result.String(), nil
}
