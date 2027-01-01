// Command convert-in-steps runs the parts of a conversion that are separate actions, see
// internal/bstbuild/steps.
//
//	convert-in-steps provide <inputs.json> <output>
//	convert-in-steps attempt <inputs.json> <output>
//	convert-in-steps combine <inputs.json> <output>
//	convert-in-steps interface <output> <attempt>...
//	convert-in-steps needed <element> <output of narrow-sources> <attempt>... [configured [<output of narrow-sources> <attempt>...]]
//
// The last one always fails, see [steps.Needed].
package main

import (
	"errors"
	"os"
	"slices"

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
	case "interface":
		return steps.Interface(arguments[1:], arguments[0])
	case "needed":
		attempts, configured := arguments[2:], []string(nil)
		if i := slices.Index(attempts, "configured"); i >= 0 {
			attempts, configured = attempts[:i], attempts[i+1:]
		}
		return steps.Needed(arguments[0], arguments[1], attempts, configured)
	}
	return errors.New("the first argument has to be provide, attempt, combine, interface or needed")
}

func main() {
	program.Main(func(log *os.File) error {
		if len(os.Args) < 4 {
			return errors.New("usage: convert-in-steps (provide|attempt|combine|interface|needed) arguments")
		}
		return run(os.Args[1], os.Args[2:], log)
	})
}
