package dryrun

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"regexp"
	"regexp/syntax"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/sliceutil"
)

// Given the option -export-symbols-regex, Libtool asks nm for the symbols of a library and
// writes the ones that match to a version script. Without compiled code there are none. The
// linker also takes patterns, though not regular expressions, which has the same result.

// maximumPatterns is how many of these an expression can be the same as.
const maximumPatterns = 1000

// emptyScript is what Libtool writes if there are no symbols.
var emptyScript = regexp.MustCompile(`\A\{\s*global:\s*local: \*; \};\s*\z`)

var repeated = regexp.MustCompile(`\*+`)

var errNoPattern = errors.New("linker scripts have no such patterns")

const (
	start = "^"
	end   = "$"
)

// addExportedSymbols completes the version scripts of libraries for which Libtool got a
// regular expression. It removes those that it can't write, as these would hide everything.
// The result has the contents of each script by its path in the sandbox, nil if removed.
func (d *dryRun) addExportedSymbols() (map[string][]byte, error) {
	scripts := map[string][]byte{}
	return scripts, d.eachLine(func(line []byte) error {
		match := executed.FindSubmatch(line)
		if match == nil {
			return nil
		}
		expression, output := "", ""
		matches := argument.FindAllSubmatch(match[2], -1)
		for i, a := range matches[:max(len(matches)-1, 0)] {
			switch next := string(matches[i+1][1]); string(a[1]) {
			case "-export-symbols-regex":
				expression = unescape(next)
			case "-o":
				output = next
			}
		}
		name, isLibrary := strings.CutSuffix(output, ".la")
		if expression == "" || !isLibrary {
			return nil
		}
		directory := "/" + strings.TrimPrefix(string(match[1]), "/")
		if path.IsAbs(name) {
			directory = "/"
		}
		full := path.Join(directory, path.Dir(name), ".libs", path.Base(name)+".ver")
		name, ok := strings.CutPrefix(full, d.Element.BuildRoot+"/")
		if !ok {
			return nil
		}
		contents, changed, err := completeScript(d.root+"/"+name, expression)
		if changed {
			scripts[full] = contents
		}
		return err
	})
}

// unescape returns an argument as it was before it got written to a trace.
func unescape(argument string) string {
	return strings.NewReplacer(`\\`, `\`, `\"`, `"`).Replace(argument)
}

// completeScript returns the new contents, nil if there is no such script anymore, and
// whether it changed any.
func completeScript(name, expression string) ([]byte, bool, error) {
	data, err := os.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil || !emptyScript.Match(data) {
		return nil, false, err
	}
	patterns, err := linkerPatterns(expression)
	if errors.Is(err, errNoPattern) {
		return nil, true, os.Remove(name)
	} else if err != nil {
		return nil, false, err
	}
	contents := []byte("{ global:\n" + strings.Join(patterns, ";\n") + ";\nlocal: *; };\n")
	return contents, true, os.WriteFile(name, contents, 0o644)
}

// linkerPatterns returns the patterns for version scripts that together match the same
// names as an extended regular expression.
func linkerPatterns(expression string) ([]string, error) {
	parsed, err := syntax.Parse(expression, syntax.POSIX)
	if err != nil {
		return nil, errNoPattern
	}
	all, err := alternatives(parsed)
	if err != nil {
		return nil, err
	}
	for i, pattern := range all {
		inner, isStart := strings.CutPrefix(pattern, start)
		inner, isEnd := strings.CutSuffix(inner, end)
		if strings.ContainsAny(inner, start+end) {
			return nil, errNoPattern
		}
		if !isStart {
			inner = "*" + inner
		}
		if !isEnd {
			inner += "*"
		}
		all[i] = repeated.ReplaceAllString(inner, "*")
	}
	return sliceutil.SortedUnique(all), nil
}

func alternatives(expression *syntax.Regexp) ([]string, error) {
	switch expression.Op {
	case syntax.OpEmptyMatch:
		return []string{""}, nil
	case syntax.OpBeginText, syntax.OpBeginLine:
		return []string{start}, nil
	case syntax.OpEndText, syntax.OpEndLine:
		return []string{end}, nil
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return []string{"?"}, nil
	case syntax.OpCapture:
		return alternatives(expression.Sub[0])
	case syntax.OpLiteral:
		for _, r := range expression.Rune {
			if !isOfSymbol(r) {
				return nil, errNoPattern
			}
		}
		return []string{string(expression.Rune)}, nil
	case syntax.OpCharClass:
		return characterClass(expression.Rune)
	case syntax.OpStar, syntax.OpPlus:
		if op := expression.Sub[0].Op; op != syntax.OpAnyChar && op != syntax.OpAnyCharNotNL {
			return nil, errNoPattern
		}
		if expression.Op == syntax.OpPlus {
			return []string{"?*"}, nil
		}
		return []string{"*"}, nil
	case syntax.OpQuest:
		all, err := alternatives(expression.Sub[0])
		return append(all, ""), err
	case syntax.OpAlternate:
		var all []string
		for _, sub := range expression.Sub {
			more, err := alternatives(sub)
			if err != nil {
				return nil, err
			}
			all = append(all, more...)
		}
		return all, nil
	case syntax.OpConcat:
		return concatenated(expression.Sub)
	}
	return nil, errNoPattern
}

func concatenated(parts []*syntax.Regexp) ([]string, error) {
	all := []string{""}
	for _, part := range parts {
		more, err := alternatives(part)
		if err != nil {
			return nil, err
		}
		if len(all)*len(more) > maximumPatterns {
			return nil, errNoPattern
		}
		var longer []string
		for _, first := range all {
			for _, second := range more {
				longer = append(longer, first+second)
			}
		}
		all = longer
	}
	return all, nil
}

// isOfSymbol returns whether compilers use a character in names.
func isOfSymbol(r rune) bool {
	return r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r == '_' || r == '.'
}

// characterClass returns the pattern for ranges of characters.
func characterClass(ranges []rune) ([]string, error) {
	var in, out strings.Builder
	for r := rune('.'); r <= 'z'; r++ {
		if !isOfSymbol(r) {
			continue
		}
		contains := false
		for i := 0; i < len(ranges); i += 2 {
			contains = contains || r >= ranges[i] && r <= ranges[i+1]
		}
		if contains {
			in.WriteRune(r)
		} else {
			out.WriteRune(r)
		}
	}
	switch {
	case in.Len() == 0:
		return nil, errNoPattern
	case out.Len() == 0:
		return []string{"?"}, nil
	case out.Len() < in.Len():
		return []string{"[!" + out.String() + "]"}, nil
	}
	return []string{"[" + in.String() + "]"}, nil
}
