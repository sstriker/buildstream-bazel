// Command convert-in-steps runs the parts of a conversion that are separate actions, see
// internal/bstbuild/steps.
//
//	convert-in-steps provide <inputs.json> <output>
//	convert-in-steps attempt <inputs.json> <output>
//	convert-in-steps combine <inputs.json> <output>
//	convert-in-steps describe <inputs.json> <output>
//	convert-in-steps compare <output> <description> <stored>...
//	convert-in-steps interface <output> <attempt>...
//	convert-in-steps needed <inputs.json>
//
// The last one always fails, see [steps.Needed].
package main

import (
	"errors"
	"os"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/program"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/steps"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

func run(command string, arguments []string, log *os.File) error {
	switch command {
	case "provide":
		in := &steps.ProvideInputs{}
		if err := pyjson.ReadFile(arguments[0], in); err != nil {
			return err
		}
		return steps.Provide(in, arguments[1])
	case "attempt":
		in := &steps.AttemptInputs{}
		if err := pyjson.ReadFile(arguments[0], in); err != nil {
			return err
		}
		return steps.Attempt(in, arguments[1], log)
	case "combine":
		in := &steps.CombineInputs{}
		if err := pyjson.ReadFile(arguments[0], in); err != nil {
			return err
		}
		return steps.Combine(in, arguments[1], log)
	case "describe":
		in := &steps.DescriptionInputs{}
		if err := pyjson.ReadFile(arguments[0], in); err != nil {
			return err
		}
		return steps.Describe(in, arguments[1])
	case "compare":
		return errors.Join(steps.Compare(arguments[1], arguments[2:]), os.WriteFile(arguments[0], nil, 0o644))
	case "interface":
		return steps.Interface(arguments[1:], arguments[0])
	case "needed":
		in := &steps.NeededInputs{}
		if err := pyjson.ReadFile(arguments[0], in); err != nil {
			return err
		}
		return steps.Needed(in)
	}
	return errors.New("the first argument has to be provide, attempt, combine, describe, compare, interface or needed")
}

func main() {
	program.Main(func(log *os.File) error {
		if len(os.Args) < 3 {
			return errors.New("usage: convert-in-steps (provide|attempt|combine|describe|compare|interface|needed) arguments")
		}
		return run(os.Args[1], os.Args[2:], log)
	})
}
