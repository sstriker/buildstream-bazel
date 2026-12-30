// recognize-toolchain finds out which toolchains elements use, by asking the
// compilers instead of by names of elements.
//
//	recognize-toolchain inspect [--owners owners.json] [--traces] [--runnable] [--files] --out toolchains.json <driver or trace>...
//
// This runs in the sandbox of an element. It writes what the compilers are, which
// files belong to each, and which elements these are from. The owners are the names
// of the elements that provide files, by path. A driver can have the options that
// select what it compiles for, as in "clang --target=aarch64-linux-gnu". With --traces, the arguments are
// traces of build-tracer, which tell what compilers a build runs. With --runnable,
// it ignores those that don't run, and it's fine if there are none.
//
//	recognize-toolchain converge [--sources sources.json] --out stages.json <element>=<toolchains.json>...
//
// This writes the different toolchains among those of all elements: what elements
// each is from, which one built it, which others have the same files, and what uses
// it. The sources are lists of the elements that others consist of, by name.
//
// See docs/design/toolchains.md.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/sstriker/buildstream-bazel/converter/internal/toolchain/recognize"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "recognize-toolchain:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "inspect":
			return inspect(args[1:])
		case "converge":
			return converge(args[1:])
		}
	}
	return fmt.Errorf("the first argument has to be inspect or converge")
}

func inspect(args []string) error {
	flags := flag.NewFlagSet("inspect", flag.ContinueOnError)
	owners := flags.String("owners", "", "JSON file with the element that provides each path")
	traces := flags.Bool("traces", false, "whether the arguments are traces, instead of compilers")
	runnable := flags.Bool("runnable", false, "whether to ignore compilers that don't run")
	files := flags.Bool("files", false, "whether to write the list of files as well")
	out := flags.String("out", "", "file to write")
	if err := flags.Parse(args); err != nil {
		return err
	}
	var drivers []recognize.Compiler
	for _, argument := range flags.Args() {
		if words := strings.Fields(argument); len(words) > 0 && !*traces {
			drivers = append(drivers, recognize.NewCompiler(words[0], words[1:]))
		}
	}
	if *traces {
		var err error
		if drivers, err = traced(flags.Args()); err != nil {
			return err
		}
	}
	if len(drivers) == 0 || *out == "" {
		return fmt.Errorf("there are no compilers, or --out is missing")
	}
	if *runnable {
		if drivers = recognize.Runnable(drivers); len(drivers) == 0 {
			return write(*out, []*recognize.Toolchain{})
		}
	}
	toolchains, err := recognize.Inspect(drivers)
	if err != nil {
		return err
	}
	provided := map[string]string{}
	if *owners != "" {
		if err := read(*owners, &provided); err != nil {
			return err
		}
	}
	for _, t := range toolchains {
		if *owners != "" {
			t.Attribute(provided)
		}
		if !*files {
			t.Files = nil
		}
	}
	return write(*out, toolchains)
}

// traced returns the compilers that traces have.
func traced(paths []string) ([]recognize.Compiler, error) {
	var result []recognize.Compiler
	for _, path := range paths {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		drivers, err := recognize.Drivers(file)
		file.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		result = append(result, drivers...)
	}
	return result, nil
}

func converge(args []string) error {
	flags := flag.NewFlagSet("converge", flag.ContinueOnError)
	sources := flags.String("sources", "", "JSON file with lists of the elements that others consist of")
	out := flags.String("out", "", "file to write")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *out == "" {
		return fmt.Errorf("--out is missing")
	}
	consists := map[string][]string{}
	if *sources != "" {
		if err := read(*sources, &consists); err != nil {
			return err
		}
	}
	uses := map[string][]*recognize.Toolchain{}
	for _, argument := range flags.Args() {
		element, path, ok := strings.Cut(argument, "=")
		if !ok {
			return fmt.Errorf("%s doesn't have the form <element>=<path>", argument)
		}
		var toolchains []*recognize.Toolchain
		if err := read(path, &toolchains); err != nil {
			return err
		}
		uses[element] = toolchains
	}
	stages, err := recognize.Converge(uses, consists)
	if err != nil {
		return err
	}
	return write(*out, map[string]any{"toolchains": stages})
}

func read(path string, value any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, value); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func write(path string, value any) error {
	data, err := json.MarshalIndent(value, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o666)
}
