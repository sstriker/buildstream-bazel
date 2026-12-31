package tracenorm

import (
	"container/heap"
	"path/filepath"
	"slices"
	"strings"
)

// orderLines puts the lines of a trace in an order that is the same for every
// run of a build, even if it runs commands in parallel.
//
// Commands that refer to the same file, of which at least one changes it, stay
// in the order in which they ran. Consumers depend on this: an archive may get
// deleted and created again, and objects may get copied before linking them.
// Builds need to run such commands in a fixed order themselves. All others are
// sorted. Files that got read come last, without duplicates.
func orderLines(lines []string) []string {
	var commands, reads []string
	for _, line := range lines {
		if strings.HasPrefix(line, "openat(") {
			reads = append(reads, line)
		} else {
			commands = append(commands, line)
		}
	}
	slices.Sort(reads)
	return append(orderCommands(commands), slices.Compact(reads)...)
}

func orderCommands(lines []string) []string {
	// Commands that need to come after a command, and the number of ones
	// that need to come before it.
	successors := make([][]int, len(lines))
	predecessors := make([]int, len(lines))
	after := func(i, j int) {
		if i != j {
			successors[i] = append(successors[i], j)
			predecessors[j]++
		}
	}

	type usage struct {
		writer  int
		readers []int
	}
	files := map[string]*usage{}
	for i, line := range lines {
		reads, writes := usedFiles(line)
		for _, name := range reads {
			u, ok := files[name]
			if !ok {
				u = &usage{writer: -1}
				files[name] = u
			}
			if u.writer >= 0 {
				after(u.writer, i)
			}
			u.readers = append(u.readers, i)
		}
		for _, name := range writes {
			if u, ok := files[name]; ok {
				if u.writer >= 0 {
					after(u.writer, i)
				}
				for _, reader := range u.readers {
					after(reader, i)
				}
			}
			files[name] = &usage{writer: i}
		}
	}

	ready := &lineHeap{lines: lines}
	for i, n := range predecessors {
		if n == 0 {
			ready.indices = append(ready.indices, i)
		}
	}
	heap.Init(ready)
	ordered := make([]string, 0, len(lines))
	for ready.Len() > 0 {
		i := heap.Pop(ready).(int)
		ordered = append(ordered, lines[i])
		for _, j := range successors[i] {
			if predecessors[j]--; predecessors[j] == 0 {
				heap.Push(ready, j)
			}
		}
	}
	return ordered
}

// lineHeap has the indices of lines, of which the lowest line comes first.
type lineHeap struct {
	lines   []string
	indices []int
}

func (h *lineHeap) Len() int { return len(h.indices) }

func (h *lineHeap) Less(i, j int) bool {
	a, b := h.indices[i], h.indices[j]
	if c := strings.Compare(h.lines[a], h.lines[b]); c != 0 {
		return c < 0
	}
	return a < b
}

func (h *lineHeap) Swap(i, j int) { h.indices[i], h.indices[j] = h.indices[j], h.indices[i] }

func (h *lineHeap) Push(x any) { h.indices = append(h.indices, x.(int)) }

func (h *lineHeap) Pop() any {
	last := len(h.indices) - 1
	i := h.indices[last]
	h.indices = h.indices[:last]
	return i
}

// cutQuoted returns the contents of the first quoted string, still escaped, and what
// comes before and after it.
func cutQuoted(s string) (before, contents, after string, ok bool) {
	start := strings.IndexByte(s, '"')
	if start < 0 {
		return s, "", "", false
	}
	for i := start + 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			return s[:start], s[start+1 : i], s[i+1:], true
		}
	}
	return s, "", "", false
}

// parseExecve returns the working directory and arguments of an execve line.
func parseExecve(line string) (cwd string, argv []string) {
	if rest, ok := strings.CutPrefix(line, "cwd:"); ok {
		if before, name, after, ok := cutQuoted(rest); ok && before == "" {
			cwd = unquoteStrace(name)
			line = after
		}
	}
	_, line, ok := strings.Cut(line, "execve(")
	if !ok {
		return cwd, nil
	}
	// The first string is the path of the program.
	for i := 0; ; i++ {
		var argument string
		if _, argument, line, ok = cutQuoted(line); !ok {
			return cwd, argv
		}
		if i > 0 {
			argv = append(argv, unquoteStrace(argument))
		}
	}
}

// usedFiles returns the files that a command refers to. Not all of these need
// to be files, as this doesn't know the options of all commands.
func usedFiles(line string) (reads, writes []string) {
	cwd, argv := parseExecve(line)
	if len(argv) == 0 {
		return nil, nil
	}
	f := fileUsage{cwd: cwd}
	switch bin := filepath.Base(argv[0]); {
	case bin == "ar" || strings.HasSuffix(bin, "-ar"):
		f.archive(argv[1:])
	case bin == "rm" || bin == "strip" || strings.HasSuffix(bin, "ranlib"):
		for _, name := range operands(argv[1:]) {
			f.write(name)
		}
	case bin == "cp" || bin == "ln" || bin == "mv" || bin == "install":
		f.copy(operands(argv[1:]), bin == "mv")
	default:
		f.other(argv[1:])
	}
	return f.reads, f.writes
}

func operands(args []string) []string {
	return slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "" || strings.HasPrefix(a, "-") })
}

type fileUsage struct {
	cwd           string
	reads, writes []string
}

func (f *fileUsage) absolute(name string) string {
	if filepath.IsAbs(name) {
		return filepath.Clean(name)
	}
	return filepath.Join(f.cwd, name)
}

// directoryKey stands for all files in a directory.
func directoryKey(directory string) string { return directory + "/*" }

func (f *fileUsage) read(name string) {
	p := f.absolute(name)
	f.reads = append(f.reads, p, directoryKey(filepath.Dir(p)))
}

func (f *fileUsage) write(name string) {
	p := f.absolute(name)
	if name == "-" || strings.HasPrefix(p, "/dev/") {
		// Standard output, or a device.
		return
	}
	f.writes = append(f.writes, p)
	f.reads = append(f.reads, directoryKey(filepath.Dir(p)))
	if base, ok := strings.CutSuffix(filepath.Base(p), ".gch"); ok {
		f.writes = append(f.writes, precompiledKey(base))
	}
}

// precompiledKey stands for all precompiled headers with a name. Compilers
// search these in the directories for headers.
func precompiledKey(header string) string { return "precompiled:" + header }

func (f *fileUsage) archive(args []string) {
	for len(args) > 2 && args[0] == "--plugin" {
		args = args[2:]
	}
	if len(args) < 2 {
		return
	}
	if strings.Contains(args[0], "x") {
		// The names of the objects that it extracts are unknown.
		f.read(args[1])
		f.writes = append(f.writes, directoryKey(f.absolute(".")))
		return
	}
	f.write(args[1])
	for _, name := range operands(args[2:]) {
		f.read(name)
	}
}

func (f *fileUsage) copy(names []string, move bool) {
	if len(names) < 2 {
		return
	}
	sources, destination := names[:len(names)-1], names[len(names)-1]
	for _, name := range sources {
		if move {
			f.write(name)
		} else {
			f.read(name)
		}
		f.write(filepath.Join(destination, filepath.Base(name)))
	}
	// Builds may install files into the same directory in parallel.
	if len(sources) == 1 && filepath.Ext(destination) != "" {
		f.write(destination)
	}
}

// flagsWithoutFile are options of compilers whose argument looks like a file,
// but that don't use it. If GCC uses pipes, the compiler that has such an option
// runs in parallel with the assembler that creates the file.
var flagsWithoutFile = map[string]bool{
	"-MT": true, "-MQ": true, "-auxbase": true, "-auxbase-strip": true,
	"-dumpbase": true, "-dumpbase-ext": true, "-dumpdir": true,
}

func (f *fileUsage) other(args []string) {
	compiles, output := false, false
	for i, a := range args {
		previous := ""
		if i > 0 {
			previous = args[i-1]
		}
		switch {
		case flagsWithoutFile[previous]:
		case previous == "-o":
			output = true
			f.write(a)
		case previous == "-include":
			f.read(a)
			f.reads = append(f.reads, precompiledKey(filepath.Base(a)))
		case a == "-c":
			compiles = true
		case a != "" && !strings.HasPrefix(a, "-"):
			f.read(a)
		}
	}
	if compiles && !output {
		for _, name := range operands(args) {
			base := filepath.Base(name)
			if ext := filepath.Ext(base); ext != "" && ext != ".o" {
				f.write(strings.TrimSuffix(base, ext) + ".o")
			}
		}
	}
}
