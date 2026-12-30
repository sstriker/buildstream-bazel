package main

import (
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/recognize"
)

// profile tells what commands spend their time on when nothing gets compiled. It is
// to find out which tools are worth a recognizer with a stand-in, or which sources
// conversions don't have to depend on.
type profile struct {
	Programs []*programProfile `json:"programs"`
	// Sources is the number of files that there were before the build.
	Sources int `json:"sources"`
	// Compiled is how many of these only compilers read.
	Compiled int `json:"sources_only_compiled"`
	// Unread is how many no command read, by directory and extension, like "tests/*.txt".
	Unread map[string]int `json:"sources_not_read"`
	// Copied is how many of these only got installed as they are.
	Copied map[string]int `json:"sources_only_copied"`
}

// programProfile is about all times that a program ran, including what that ran in
// turn. Shells that just run a command don't count, but scripts do.
type programProfile struct {
	Name string `json:"name"`
	Runs int    `json:"runs"`
	// Elapsed and Processor are in milliseconds.
	Elapsed   int64 `json:"elapsed"`
	Processor int64 `json:"processor"`
	// Compiling is the part of Processor that is due to it being a program of the
	// project, or to it running a compiler.
	Compiling int64 `json:"compiling,omitempty"`
	// Written is how many files of the tree it wrote.
	Written int `json:"written"`
	// HasStandIn is whether there is a recognizer for it.
	HasStandIn bool `json:"has_stand_in,omitempty"`
	// Example has the arguments of the run that took longest.
	Example []string `json:"example"`

	longest int64
}

// scriptOrProgram returns what to call a process: the name of the script in case of an
// interpreter. It is empty for shells that got a command as argument.
func scriptOrProgram(p *tracedProcess) string {
	name := filepath.Base(p.Program)
	switch strings.TrimRight(name, "0123456789.") {
	case "sh", "bash", "dash", "perl", "python", "awk", "gawk", "mawk", "ruby", "tclsh", "guile":
	default:
		return name
	}
	for _, a := range p.Arguments[min(1, len(p.Arguments)):] {
		if !strings.HasPrefix(a, "-") {
			return filepath.Base(a)
		}
		if a == "-c" || a == "-e" {
			break
		}
	}
	if strings.HasSuffix(name, "sh") {
		return ""
	}
	return name
}

// lastImage returns the last one of the programs that replaced each other, starting
// with the given one. It knows how much time that process took as a whole.
func lastImage(p *tracedProcess) *tracedProcess {
	for i := 0; i < len(p.children); i++ {
		if p.children[i].Replaces {
			p, i = p.children[i], -1
		}
	}
	return p
}

// isCompiler returns whether a program compiles, assembles or links. Compiler-stand-in
// runs the ones that drivers use directly.
func isCompiler(name string) bool {
	switch name {
	case "cc1", "cc1plus", "cc1obj", "cc1objplus", "collect2", "as":
		return true
	}
	return isCompilerDriver(name)
}

// profile summarizes the processes.
func (p *processes) profile() (*profile, error) {
	byName := map[string]*programProfile{}
	usage := func(q *tracedProcess) int64 { return lastImage(q).Processor }
	var add func(q *tracedProcess, into *programProfile)
	add = func(q *tracedProcess, into *programProfile) {
		for _, f := range q.Files {
			if f.Kind == "write" {
				into.Written++
			}
		}
		for _, c := range q.children {
			if isCompiler(filepath.Base(c.Program)) {
				into.Compiling += usage(c)
				continue
			}
			add(c, into)
		}
	}
	var visit func(q *tracedProcess)
	visit = func(q *tracedProcess) {
		name := ""
		if q.Program != "" && !isBuildTool(q.Program) {
			// Configure scripts only check what Make supports.
			if name = scriptOrProgram(q); name != "configure" && q.runsBuildTool() {
				name = ""
			}
		}
		if name == "" {
			for _, c := range q.children {
				visit(c)
			}
			return
		}
		into := byName[name]
		if into == nil {
			_, known := recognize.StandInTools()[name]
			into = &programProfile{Name: name, HasStandIn: known}
			byName[name] = into
		}
		elapsed := lastImage(q).End - q.Start
		if into.Runs++; into.Runs == 1 || elapsed > into.longest {
			into.longest, into.Example = elapsed, q.Arguments
		}
		into.Elapsed += elapsed
		into.Processor += usage(q)
		add(q, into)
	}
	for _, q := range p.all {
		if q.parent == nil {
			visit(q)
		}
	}
	result := &profile{Programs: []*programProfile{}, Unread: map[string]int{}, Copied: map[string]int{}}
	for _, name := range sortedNames(byName) {
		result.Programs = append(result.Programs, byName[name])
	}
	slices.SortStableFunc(result.Programs, func(a, b *programProfile) int { return int(b.Processor - a.Processor) })
	if p.sources == "" {
		return result, nil
	}
	// Which kinds of programs read a file.
	type readers struct{ compilers, copies, others bool }
	read := map[string]readers{}
	for _, a := range p.accesses {
		if a.Kind != "read" && a.Kind != "update" {
			continue
		}
		r := read[a.Path]
		switch {
		case a.process.compiles:
			r.compilers = true
		case a.process.onlyInstalls():
			r.copies = true
		default:
			r.others = true
		}
		read[a.Path] = r
	}
	return result, filepath.WalkDir(p.sources, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		name, err := filepath.Rel(p.sources, path)
		if err != nil {
			return err
		}
		result.Sources++
		kind := filepath.ToSlash(filepath.Dir(name)) + "/*" + filepath.Ext(name)
		switch read[filepath.ToSlash(name)] {
		case readers{}:
			result.Unread[kind]++
		case readers{copies: true}:
			result.Copied[kind]++
		case readers{compilers: true}:
			result.Compiled++
		}
		return nil
	})
}

// onlyInstalls returns whether a process copies files to where they get installed, so
// that what these contain doesn't matter to it.
func (p *tracedProcess) onlyInstalls() bool {
	return copies(p.Program) && !slices.ContainsFunc(p.Files, func(f tracedAccess) bool { return f.Kind == "write" || f.Kind == "update" })
}
