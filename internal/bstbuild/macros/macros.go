// Package macros finds out which files C code includes if it builds their names with macros:
//
//	#define BACKEND i386_
//	#define NAME(a, b) STRING (PASTE (a, b))
//	#include NAME (BACKEND, reloc.def)
//
// It doesn't consider conditions. So a macro can have several definitions, and code can include
// any of what these result in.
package macros

import (
	"regexp"
	"slices"
	"strings"
)

// Limits for code in which macros have many definitions, or refer to many others.
const (
	maximumResults = 64
	maximumSteps   = 10000
)

// definition is what a macro stands for.
type definition struct {
	// isFunction is whether it takes parameters.
	isFunction bool
	parameters []string
	body       []token
}

// Definitions has those of each macro.
type Definitions map[string][]definition

type token struct {
	text string
	// spaced is whether there is space before it.
	spaced bool
	// hidden has the macros that this is a result of. These don't get expanded again.
	hidden []string
}

var (
	tokens     = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|\w+|##|\.\.\.|\S`)
	identifier = regexp.MustCompile(`\A[A-Za-z_]\w*\z`)
	comment    = regexp.MustCompile(`/\*.*?(?:\*/|\z)|//.*`)
	defines    = regexp.MustCompile(`(?m)^[ \t]*#[ \t]*define[ \t]+(?:[^\\\n]|\\.|\\\n)*`)
	computed   = regexp.MustCompile(`(?m)^[ \t]*#[ \t]*(?:include|include_next|import)[ \t]+([A-Za-z_]\w*[ \t]*(?:\(.*\))?)[ \t]*(?:/[/*].*)?\r?$`)
	defined    = regexp.MustCompile(`(?s)\A[ \t]*#[ \t]*define[ \t]+(\w+)(\([^)]*\))?(.*)\z`)
)

func tokenize(text string) []token {
	text = comment.ReplaceAllString(text, " ")
	var result []token
	end := 0
	for _, match := range tokens.FindAllStringIndex(text, -1) {
		result = append(result, token{text: text[match[0]:match[1]], spaced: match[0] > end})
		end = match[1]
	}
	return result
}

// Includes returns what #include directives have instead of the name of a file.
func Includes(code []byte) []string {
	var result []string
	for _, match := range computed.FindAllSubmatch(code, -1) {
		result = append(result, strings.TrimSpace(string(match[1])))
	}
	return result
}

// Lines returns the lines that define macros with the given names.
func Lines(code []byte, names map[string]bool) [][]byte {
	var result [][]byte
	for _, line := range defines.FindAll(code, -1) {
		if match := defined.FindSubmatch(line); match != nil && names[string(match[1])] {
			result = append(result, line)
		}
	}
	return result
}

// Add adds the definitions in code.
func (d Definitions) Add(code []byte) {
	for _, line := range defines.FindAll(code, -1) {
		d.AddLine(string(line))
	}
}

// AddLine adds one, including the #define.
func (d Definitions) AddLine(line string) {
	match := defined.FindStringSubmatch(strings.ReplaceAll(line, "\\\n", " "))
	if match == nil {
		return
	}
	added := definition{isFunction: match[2] != "", body: tokenize(match[3])}
	for _, p := range strings.Split(strings.Trim(match[2], "()"), ",") {
		switch p = strings.TrimSpace(p); {
		case p == "...":
			added.parameters = append(added.parameters, "__VA_ARGS__")
		case p != "":
			added.parameters = append(added.parameters, strings.TrimSuffix(p, "..."))
		}
	}
	// Files often have the same one.
	if !slices.ContainsFunc(d[match[1]], func(other definition) bool { return other.equal(&added) }) {
		d[match[1]] = append(d[match[1]], added)
	}
}

func (n *definition) equal(other *definition) bool {
	return n.isFunction == other.isFunction && slices.Equal(n.parameters, other.parameters) &&
		slices.EqualFunc(n.body, other.body, func(a, b token) bool { return a.text == b.text && a.spaced == b.spaced })
}

// isName is whether the macro just stands for the name of a file.
func (n *definition) isName() bool {
	return !n.isFunction && len(n.body) > 0 && (n.body[0].text[0] == '"' || n.body[0].text == "<")
}

// Builds returns the macros that something uses to build the name of a file. That doesn't
// include those that just stand for one, unless there is another definition.
func (d Definitions) Builds(expression string) map[string]bool {
	result := map[string]bool{}
	var visit func(tokens []token)
	visit = func(tokens []token) {
		for _, t := range tokens {
			definitions := d[t.text]
			if result[t.text] || !slices.ContainsFunc(definitions, func(n definition) bool { return !n.isName() }) {
				continue
			}
			result[t.text] = true
			for _, n := range definitions {
				visit(n.body)
			}
		}
	}
	visit(tokenize(expression))
	return result
}

// Names returns all names of files that something can stand for, including the quotes or
// angle brackets.
func (d Definitions) Names(expression string) []string {
	e := &expansion{definitions: d}
	var result []string
	for _, tokens := range e.expand(tokenize(expression)) {
		if name := fileName(tokens); name != "" && !slices.Contains(result, name) {
			result = append(result, name)
		}
	}
	return result
}

func fileName(tokens []token) string {
	if len(tokens) == 0 {
		return ""
	}
	if text := tokens[0].text; text[0] == '"' {
		return text
	}
	if text := join(tokens); text[0] == '<' && text[len(text)-1] == '>' {
		return text
	}
	return ""
}

func join(tokens []token) string {
	var result strings.Builder
	for i, t := range tokens {
		if t.spaced && i > 0 {
			result.WriteByte(' ')
		}
		result.WriteString(t.text)
	}
	return result.String()
}

type expansion struct {
	definitions Definitions
	steps       int
}

// expand returns what tokens can result in.
func (e *expansion) expand(tokens []token) [][]token {
	var result [][]token
	queue := [][]token{tokens}
	for len(queue) > 0 && len(result) < maximumResults {
		current := queue[0]
		queue = queue[1:]
		if others := e.expandFirst(current); others != nil {
			queue = append(queue, others...)
		} else {
			result = append(result, current)
		}
	}
	return result
}

// expandFirst returns what there can be after it expands the first macro, or nothing if there
// is none.
func (e *expansion) expandFirst(tokens []token) [][]token {
	for i, t := range tokens {
		if !identifier.MatchString(t.text) || slices.Contains(t.hidden, t.text) {
			continue
		}
		var result [][]token
		for _, n := range e.definitions[t.text] {
			arguments, rest := [][]token(nil), tokens[i+1:]
			if n.isFunction {
				if arguments, rest = parseArguments(rest, len(n.parameters)); arguments == nil {
					continue
				}
			}
			if e.steps++; e.steps > maximumSteps {
				return nil
			}
			for _, body := range e.substitute(&n, arguments) {
				for j := range body {
					body[j].hidden = append(slices.Clone(body[j].hidden), append(slices.Clone(t.hidden), t.text)...)
				}
				if len(body) > 0 {
					body[0].spaced = t.spaced
				}
				result = append(result, slices.Concat(tokens[:i], body, rest))
			}
		}
		if result != nil {
			return result
		}
	}
	return nil
}

// parseArguments returns those that follow the name of a macro, and what is after that. It
// returns nothing if there aren't any.
func parseArguments(tokens []token, count int) (arguments [][]token, rest []token) {
	if len(tokens) == 0 || tokens[0].text != "(" {
		return nil, nil
	}
	arguments = [][]token{{}}
	depth := 0
	for i, t := range tokens {
		switch {
		case t.text == "(":
			depth++
		case t.text == ")":
			depth--
		}
		switch {
		case depth == 0:
			return arguments, tokens[i+1:]
		case i == 0:
		case depth == 1 && t.text == "," && len(arguments) < count:
			arguments = append(arguments, []token{})
		default:
			arguments[len(arguments)-1] = append(arguments[len(arguments)-1], t)
		}
	}
	return nil, nil
}

// substitute returns what the body of a macro can be with its arguments.
func (e *expansion) substitute(n *definition, arguments [][]token) [][]token {
	results := [][]token{{}}
	addAll := func(alternatives [][]token) {
		var added [][]token
		for _, r := range results {
			for _, a := range alternatives {
				if len(added) < maximumResults {
					added = append(added, slices.Concat(r, a))
				}
			}
		}
		results = added
	}
	argument := func(i int) []token {
		if i >= len(n.body) {
			return nil
		}
		if p := slices.Index(n.parameters, n.body[i].text); p >= 0 && p < len(arguments) {
			return slices.Clone(arguments[p])
		}
		return nil
	}
	isParameter := func(i int) bool { return i < len(n.body) && slices.Contains(n.parameters, n.body[i].text) }
	isPasted := func(i int) bool {
		return i > 0 && n.body[i-1].text == "##" || i+1 < len(n.body) && n.body[i+1].text == "##"
	}
	for i := 0; i < len(n.body); i++ {
		t := n.body[i]
		switch {
		case t.text == "#" && n.isFunction && isParameter(i+1):
			i++
			addAll([][]token{{{text: `"` + join(argument(i)) + `"`, spaced: t.spaced}}})
		case isParameter(i):
			alternatives := [][]token{argument(i)}
			if !isPasted(i) {
				alternatives = e.expand(alternatives[0])
			}
			for _, a := range alternatives {
				if len(a) > 0 {
					a[0].spaced = t.spaced
				}
			}
			addAll(alternatives)
		default:
			addAll([][]token{{t}})
		}
	}
	for i, r := range results {
		results[i] = paste(r)
	}
	return results
}

// paste combines the tokens next to each ##.
func paste(tokens []token) []token {
	var result []token
	for i := 0; i < len(tokens); i++ {
		if tokens[i].text != "##" || i+1 == len(tokens) || len(result) == 0 {
			result = append(result, tokens[i])
			continue
		}
		i++
		result[len(result)-1].text += tokens[i].text
		result[len(result)-1].hidden = nil
	}
	return result
}
