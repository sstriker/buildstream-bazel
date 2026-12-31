package gitstandin

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

// arguments goes over the arguments of a command.
type arguments struct{ rest []string }

func newArguments(all []string) *arguments { return &arguments{rest: all} }

func (a *arguments) next() (string, bool) {
	if len(a.rest) == 0 {
		return "", false
	}
	result := a.rest[0]
	a.rest = a.rest[1:]
	return result, true
}

// options has what a command accepts.
type options struct {
	// flags have no value. Those that start with a dash and a letter can be
	// combined, such as -zs.
	flags string
	// values have one, either after an equals sign or as the next argument. The
	// latter only goes for those that end in an equals sign.
	values string
}

// parsed is what a command got.
type parsed struct {
	flags      map[string]bool
	values     map[string][]string
	positional []string
	// paths are what follows --, and hasPaths whether that is there.
	paths    []string
	hasPaths bool
}

// parse is strict: any other option can change what the output is.
func (o options) parse(all []string) (*parsed, error) {
	p := &parsed{flags: map[string]bool{}, values: map[string][]string{}}
	a := newArguments(all)
	onlyRevisions := false
	for {
		argument, ok := a.next()
		if !ok {
			return p, nil
		}
		switch {
		case argument == "--":
			p.paths, p.hasPaths = a.rest, true
			return p, nil
		case argument == "--end-of-options":
			onlyRevisions = true
		case onlyRevisions || !strings.HasPrefix(argument, "-") || argument == "-":
			p.positional = append(p.positional, argument)
		default:
			if err := o.option(p, a, argument); err != nil {
				return nil, err
			}
		}
	}
}

func (o options) option(p *parsed, a *arguments, argument string) error {
	flags, values := strings.Fields(o.flags), strings.Fields(o.values)
	name, value, hasValue := strings.Cut(argument, "=")
	if !hasValue && slices.Contains(flags, argument) {
		p.flags[argument] = true
		return nil
	}
	if hasValue && (slices.Contains(values, name) || slices.Contains(values, name+"=")) {
		p.values[name] = append(p.values[name], value)
		return nil
	}
	if !hasValue && slices.Contains(values, name+"=") {
		value, _ = a.next()
		p.values[name] = append(p.values[name], value)
		return nil
	}
	if !strings.HasPrefix(argument, "--") && len(argument) > 2 {
		// Such as -n1, or -zs.
		if slices.Contains(values, argument[:2]+"=") {
			p.values[argument[:2]] = append(p.values[argument[:2]], argument[2:])
			return nil
		}
		for _, letter := range argument[1:] {
			if !slices.Contains(flags, "-"+string(letter)) {
				return unanswered("there is no answer for the option %s", argument)
			}
			p.flags["-"+string(letter)] = true
		}
		return nil
	}
	return unanswered("there is no answer for the option %s", argument)
}

func (p *parsed) flag(names ...string) bool {
	for _, name := range names {
		if p.flags[name] {
			return true
		}
	}
	return false
}

// value returns the last one, like git does.
func (p *parsed) value(names ...string) (string, bool) {
	for _, name := range names {
		if values := p.values[name]; len(values) > 0 {
			return values[len(values)-1], true
		}
	}
	return "", false
}

var characterClasses = regexp.MustCompile(`^\[[!^]?\]?(?:\[:\w+:\]|[^\]])*\]`)

// wildcard compiles a pattern of git. An asterisk also matches slashes.
func wildcard(pattern string) (*regexp.Regexp, error) {
	var result strings.Builder
	for i := 0; i < len(pattern); i++ {
		switch pattern[i] {
		case '*':
			result.WriteString(`(?s:.*)`)
		case '?':
			result.WriteString(`(?s:.)`)
		case '[':
			class := characterClasses.FindString(pattern[i:])
			if class == "" {
				return nil, unanswered("the pattern %q is incomplete", pattern)
			}
			i += len(class) - 1
			if class[1] == '!' {
				class = "[^" + class[2:]
			}
			result.WriteString(class)
		case '\\':
			i++
			if i == len(pattern) {
				return nil, unanswered("the pattern %q is incomplete", pattern)
			}
			result.WriteString(regexp.QuoteMeta(pattern[i : i+1]))
		default:
			result.WriteString(regexp.QuoteMeta(pattern[i : i+1]))
		}
	}
	compiled, err := regexp.Compile(`\A(?:` + result.String() + `)\z`)
	if err != nil {
		return nil, unanswered("the pattern %q is not supported", pattern)
	}
	return compiled, nil
}

// wildcards returns what tells whether any of these patterns match.
func wildcards(patterns []string) (func(string) bool, error) {
	var compiled []*regexp.Regexp
	for _, pattern := range patterns {
		expression, err := wildcard(pattern)
		if err != nil {
			return nil, err
		}
		compiled = append(compiled, expression)
	}
	return func(name string) bool {
		for _, expression := range compiled {
			if expression.MatchString(name) {
				return true
			}
		}
		return false
	}, nil
}

// selection returns what tells whether files of the repository are among those
// that a command gets the paths of, which are relative to its directory.
func (c *call) selection(paths []string) (func(*File) bool, error) {
	var included, excluded []func(*File) bool
	for _, name := range paths {
		magic, rest, err := pathMagic(name)
		if err != nil {
			return nil, err
		}
		matches, err := c.selectPath(rest)
		if err != nil {
			return nil, err
		}
		selects := func(file *File) bool {
			// Others are unset, or have a value.
			return matches(file.Path) && (magic.attribute == "" || file.Attributes[magic.attribute] == "set")
		}
		if magic.excludes {
			excluded = append(excluded, selects)
		} else {
			included = append(included, selects)
		}
	}
	any := func(list []func(*File) bool, file *File) bool {
		return slices.ContainsFunc(list, func(selects func(*File) bool) bool { return selects(file) })
	}
	return func(file *File) bool {
		return (len(included) == 0 || any(included, file)) && !any(excluded, file)
	}, nil
}

type magic struct {
	excludes  bool
	attribute string
}

var attributeName = regexp.MustCompile(`^attr:([A-Za-z0-9_.][\w.-]*)$`)

// pathMagic parses what precedes a path, such as in :(exclude,attr:binary)*.txt.
func pathMagic(name string) (magic, string, error) {
	result := magic{}
	switch {
	case !strings.HasPrefix(name, ":"):
		return result, name, nil
	case strings.HasPrefix(name, ":!"), strings.HasPrefix(name, ":^"):
		result.excludes = true
		return result, name[2:], nil
	}
	words, rest, ok := strings.Cut(name, ")")
	if !ok || !strings.HasPrefix(words, ":(") {
		return result, "", unanswered("there is no answer for paths like %s", name)
	}
	for _, word := range strings.Split(words[2:], ",") {
		match := attributeName.FindStringSubmatch(word)
		switch {
		case word == "exclude":
			result.excludes = true
		case match != nil && result.attribute == "":
			result.attribute = match[1]
		default:
			return result, "", unanswered("there is no answer for paths like %s", name)
		}
	}
	return result, rest, nil
}

// selectPath returns what tells whether a path of the repository is one that a
// command gets, or in that directory.
func (c *call) selectPath(name string) (func(string) bool, error) {
	if path.IsAbs(name) {
		if name != c.top && !strings.HasPrefix(name, c.top+"/") {
			return nil, unanswered("%s is not in %s", name, c.top)
		}
		name = path.Join(".", name[len(c.top):])
	} else {
		name = path.Join(c.prefix, name)
	}
	if name == ".." || strings.HasPrefix(name, "../") {
		return nil, unanswered("%s is not in the repository", name)
	}
	matches := func(string) bool { return false }
	if strings.ContainsAny(name, `*?[\`) {
		expression, err := wildcard(name)
		if err != nil {
			return nil, err
		}
		matches = expression.MatchString
	}
	return func(file string) bool {
		return name == "." || name == "" || file == name || strings.HasPrefix(file, name+"/") || matches(file)
	}, nil
}
