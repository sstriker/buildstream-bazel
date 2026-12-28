package recognize

import (
	"maps"
	"path"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/expand"
	shell "mvdan.cc/sh/v3/syntax"
)

type command struct {
	// args is nil if it isn't a plain command, or needs to run to know them.
	args []string
	text string
	// state is what earlier commands leave behind.
	state state
	// stateful is whether it affects the commands after it in an unknown way.
	stateful bool
}

// state is what commands of a shell can change for the ones after it.
type state struct {
	directory string
	// settings are commands that set variables and options.
	settings []string
}

// to returns the commands to get to another state, if that is possible.
func (s state) to(other state) ([]string, bool) {
	if len(s.settings) > len(other.settings) || !slices.Equal(s.settings, other.settings[:len(s.settings)]) {
		return nil, false
	}
	result := slices.Clone(other.settings[len(s.settings):])
	if s.directory != other.directory {
		quoted, err := shell.Quote(other.directory, shell.LangPOSIX)
		if err != nil {
			return nil, false
		}
		result = append(result, "cd "+quoted)
	}
	return result, true
}

// stateful has commands that affect the ones after them, so can't be separated from these.
var stateful = map[string]bool{
	".": true, "alias": true, "cd": true, "eval": true, "exec": true, "exit": true, "export": true, "popd": true,
	"pushd": true, "read": true, "set": true, "shopt": true, "source": true, "trap": true, "ulimit": true,
	"umask": true, "unset": true,
}

// variables are those that are known in advance.
type variables map[string]string

func (v variables) Get(name string) expand.Variable {
	value, ok := v[name]
	return expand.Variable{Set: ok, Exported: ok, Kind: expand.String, Str: value}
}

func (v variables) Each(f func(string, expand.Variable) bool) {
	for name := range v {
		if !f(name, v.Get(name)) {
			return
		}
	}
}

// dynamic variables have a value even if nothing sets them.
var dynamic = map[string]bool{
	"EUID": true, "HOME": true, "HOSTNAME": true, "IFS": true, "LINENO": true, "OLDPWD": true, "OPTARG": true, "OPTIND": true,
	"PATH": true, "PPID": true, "PWD": true, "RANDOM": true, "SECONDS": true, "SHELL": true, "SHLVL": true, "UID": true,
}

// isKnown returns whether the value of a variable is known. Others aren't set.
func (v variables) isKnown(name string) bool {
	_, ok := v[name]
	return ok || !dynamic[name] && !strings.HasPrefix(name, "BASH") && strings.Trim(name, "0123456789@*#?-$!") != ""
}

type parser struct {
	commands []command
	state    state
	values   variables
	// strict is whether the shell stops at any command that fails.
	strict bool
}

// parse returns the commands of a script that consists of commands that only
// run if the previous one succeeded, or nil for any other script.
func parse(script, directory string, env []string) []command {
	file, err := shell.NewParser(shell.Variant(shell.LangPOSIX)).Parse(strings.NewReader(script), "")
	if err != nil {
		return nil
	}
	p := &parser{state: state{directory: path.Clean("/" + directory)}, values: variables{}}
	for _, e := range env {
		name, value, _ := strings.Cut(e, "=")
		p.values[name] = value
	}
	if !p.sequence(file.Stmts) {
		return nil
	}
	return p.commands
}

// sequence adds commands that are separated by semicolons or newlines.
func (p *parser) sequence(statements []*shell.Stmt) bool {
	for i, s := range statements {
		// A command that fails doesn't prevent the next one from running. With
		// set -e it does, except if it is on the left side of an operator.
		if len(statements) > 1 {
			_, isBinary := s.Cmd.(*shell.BinaryCmd)
			if s.Negated || s.Background || isBinary && i < len(statements)-1 {
				if s.Background || !p.strict || !p.opaque(s) {
					return false
				}
				continue
			}
		}
		if !p.add(s) || i < len(statements)-1 && !p.strict {
			return false
		}
	}
	return true
}

// opaque adds a command that can only run as it is.
func (p *parser) opaque(s *shell.Stmt) bool {
	var text strings.Builder
	if err := shell.NewPrinter(shell.SingleLine(true)).Print(&text, s); err != nil || strings.Contains(text.String(), "\n") {
		return false
	}
	changes := false
	shell.Walk(s, func(n shell.Node) bool {
		switch n := n.(type) {
		case *shell.CallExpr:
			changes = changes || len(n.Args) == 0 || stateful[n.Args[0].Lit()]
		case *shell.DeclClause, *shell.FuncDecl, *shell.ForClause:
			// The loop's variable remains, but hardly anything uses that.
			_, isLoop := n.(*shell.ForClause)
			changes = changes || !isLoop
		case *shell.Subshell, *shell.CmdSubst:
			return false
		}
		return true
	})
	result := text.String()
	if b, ok := s.Cmd.(*shell.BinaryCmd); ok && b.Op != shell.Pipe || s.Negated {
		result = "{ " + result + "; }"
	}
	p.commands = append(p.commands, command{text: result, state: p.state, stateful: changes})
	return true
}

func (p *parser) add(s *shell.Stmt) bool {
	if s.Background {
		return false
	}
	if s.Negated || len(s.Redirs) > 0 {
		return p.opaque(s)
	}
	switch c := s.Cmd.(type) {
	case *shell.BinaryCmd:
		if c.Op == shell.AndStmt {
			return p.add(c.X) && p.add(c.Y)
		}
	case *shell.Block:
		return p.sequence(c.Stmts)
	case *shell.Subshell:
		outer := *p
		outer.values = maps.Clone(p.values)
		if !p.sequence(c.Stmts) {
			return false
		}
		// What it changes doesn't affect the commands after it.
		p.state, p.values, p.strict = outer.state, outer.values, outer.strict
		return true
	case *shell.IfClause:
		if branch, ok := p.branch(c); ok {
			return p.sequence(branch)
		}
	case *shell.DeclClause:
		if c.Variant.Value == "export" && p.assign(c.Args, "export ") {
			return true
		}
	case *shell.CallExpr:
		return p.call(s, c)
	}
	return p.opaque(s)
}

func (p *parser) call(s *shell.Stmt, c *shell.CallExpr) bool {
	if len(c.Args) == 0 {
		return p.assign(c.Assigns, "") || p.opaque(s)
	}
	var text strings.Builder
	if err := shell.NewPrinter(shell.SingleLine(true)).Print(&text, s); err != nil {
		return false
	}
	name := c.Args[0].Lit()
	result := command{text: text.String(), state: p.state, stateful: stateful[name]}
	if len(c.Assigns) == 0 {
		result.args = p.fields(c.Args)
	}
	if args := result.args; args != nil && p.change(args, len(c.Args), result.text) {
		return true
	}
	p.commands = append(p.commands, result)
	return true
}

// change applies a command that only changes the state, if it is a known one.
func (p *parser) change(args []string, words int, text string) bool {
	switch args[0] {
	case "cd":
		if len(args) != 2 || args[1] == "" || strings.HasPrefix(args[1], "-") || p.values["CDPATH"] != "" {
			return false
		}
		if !path.IsAbs(args[1]) {
			args[1] = p.state.directory + "/" + args[1]
		}
		p.state.directory = path.Clean(args[1])
		return true
	case "set":
		if len(args) != 2 || !strings.HasPrefix(args[1], "-") || strings.Trim(args[1], "-eux") != "" {
			return false
		}
		p.strict = p.strict || strings.Contains(args[1], "e")
		p.set(text)
		return true
	case "export":
		// Without quotes, a value with spaces would be several arguments.
		if len(args) != words || slices.ContainsFunc(args[1:], func(a string) bool { return strings.Index(a, "=") < 1 }) {
			return false
		}
		for _, a := range args[1:] {
			name, value, _ := strings.Cut(a, "=")
			if !p.setVariable("export ", name, value) {
				return false
			}
		}
		return true
	}
	return false
}

func (p *parser) set(text string) {
	p.state.settings = append(slices.Clip(p.state.settings), text)
}

func (p *parser) setVariable(prefix, name, value string) bool {
	quoted, err := shell.Quote(value, shell.LangPOSIX)
	if err != nil {
		return false
	}
	p.values[name] = value
	p.set(prefix + name + "=" + quoted)
	return true
}

// assign sets variables to values that are known.
func (p *parser) assign(assigns []*shell.Assign, prefix string) bool {
	type pair struct{ name, value string }
	var pairs []pair
	for _, a := range assigns {
		if a.Name == nil || a.Append || a.Index != nil || a.Array != nil || a.Naked {
			return false
		}
		value := ""
		if a.Value != nil {
			var err error
			if !p.isKnown(a.Value) {
				return false
			}
			if value, err = expand.Literal(&expand.Config{Env: p.values}, a.Value); err != nil {
				return false
			}
		}
		pairs = append(pairs, pair{a.Name.Value, value})
	}
	for _, a := range pairs {
		if !p.setVariable(prefix, a.name, a.value) {
			return false
		}
	}
	return true
}

// fields returns the arguments of a command, or nil if these aren't known.
func (p *parser) fields(words []*shell.Word) []string {
	for _, w := range words {
		if !p.isKnown(w) {
			return nil
		}
	}
	args, err := expand.Fields(&expand.Config{Env: p.values}, words...)
	if err != nil || len(args) == 0 {
		return nil
	}
	return args
}

// branch returns what an if statement runs, given that its conditions are known.
func (p *parser) branch(c *shell.IfClause) ([]*shell.Stmt, bool) {
	for ; c != nil; c = c.Else {
		if len(c.Cond) == 0 {
			return c.Then, true
		}
		if len(c.Cond) != 1 {
			return nil, false
		}
		result, ok := p.condition(c.Cond[0])
		if !ok {
			return nil, false
		}
		if result {
			return c.Then, true
		}
	}
	return nil, true
}

func (p *parser) condition(s *shell.Stmt) (result, ok bool) {
	if s.Background || len(s.Redirs) > 0 {
		return false, false
	}
	switch c := s.Cmd.(type) {
	case *shell.BinaryCmd:
		x, okX := p.condition(c.X)
		y, okY := p.condition(c.Y)
		switch c.Op {
		case shell.AndStmt:
			result, ok = x && y, okX && okY
		case shell.OrStmt:
			result, ok = x || y, okX && okY
		}
	case *shell.CallExpr:
		if len(c.Assigns) == 0 {
			result, ok = test(p.fields(c.Args))
		}
	}
	return result != s.Negated, ok
}

// test evaluates the command of this name, if it only compares strings.
func test(args []string) (result, ok bool) {
	if len(args) == 0 {
		return false, false
	}
	switch last := len(args) - 1; {
	case args[0] == "[" && args[last] == "]":
		args = args[1:last]
	case args[0] == "test":
		args = args[1:]
	case args[0] == "true" || args[0] == "false":
		return args[0] == "true", true
	default:
		return false, false
	}
	negated := len(args) > 1 && args[0] == "!"
	if negated {
		args = args[1:]
	}
	switch {
	case len(args) == 1:
		result = args[0] != ""
	case len(args) == 2 && args[0] == "-n":
		result = args[1] != ""
	case len(args) == 2 && args[0] == "-z":
		result = args[1] == ""
	case len(args) == 3 && (args[1] == "=" || args[1] == "=="):
		result = args[0] == args[2]
	case len(args) == 3 && args[1] == "!=":
		result = args[0] != args[2]
	default:
		return false, false
	}
	return result != negated, true
}

// isKnown returns whether a word doesn't have the output of commands, or other
// values that are only known when it runs. The number of processors doesn't
// affect results, so gets replaced.
func (p *parser) isKnown(word *shell.Word) bool {
	known := !strings.HasPrefix(word.Lit(), "~")
	shell.Walk(word, func(n shell.Node) bool {
		switch n := n.(type) {
		case *shell.Word:
			replaceProcessors(n.Parts)
		case *shell.DblQuoted:
			replaceProcessors(n.Parts)
		case *shell.ParamExp:
			known = known && p.values.isKnown(n.Param.Value)
		case *shell.CmdSubst, *shell.ProcSubst:
			known = false
		}
		return true
	})
	return known
}

func replaceProcessors(parts []shell.WordPart) {
	for i, p := range parts {
		if s, ok := p.(*shell.CmdSubst); ok && isProcessors(s) {
			parts[i] = &shell.Lit{Value: "1"}
		}
	}
}

func isProcessors(s *shell.CmdSubst) bool {
	if len(s.Stmts) != 1 {
		return false
	}
	call, ok := s.Stmts[0].Cmd.(*shell.CallExpr)
	return ok && len(call.Args) > 0 && call.Args[0].Lit() == "nproc"
}
