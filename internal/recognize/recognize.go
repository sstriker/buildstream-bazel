// Package recognize maps invocations of programs that generate code to what they
// write, and to rules that do the same.
//
// It is what converters know about such programs. A recognizer is a file in
// Starlark, of which this embeds several. See docs/codegen-recognizers.md.
package recognize

import (
	"fmt"
	"path/filepath"

	"github.com/sstriker/buildstream-bazel/converter/ir"
)

// Command is a recovered codegen custom-command a Recognizer
// inspects. It's the converter's authoritative view of what the build ran — the
// DRIVER tool + its argv — which is the decisive signal that lets the converter
// recognize a generator by tool (not by ambiguous file extension) and emit the
// idiomatic native Bazel rule. Populated by the codegen-lowering dispatch.
type Command struct {
	// Driver is the basename of the generator tool (argv[0]), e.g. "protoc".
	Driver string
	// Args is the tool's argv after the driver — flags + positional inputs.
	Args []string
	// Srcs are the recovered input sources (package-relative), e.g. the .proto.
	Srcs []string
	// InputFiles, when set, is the COMPLETE recovered input set — source-tree AND
	// generated/build-dir inputs (a tool whose input is itself produced by another
	// rule) — used to identify the invocation for dedup. Srcs alone is
	// source-tree-only on the execute_process path, so two calls on DISTINCT
	// generated inputs would otherwise share an (empty) source-src set and collapse.
	// Empty on paths where Srcs already lists every input (the custom-command
	// genrule srcs include generated inputs), where the key falls back to Srcs.
	InputFiles []string
	// Outs are cmake's RECORDED outputs (package-relative) — the cross-check
	// the recognizer validates its derived output set against.
	Outs []string
	// DiscoveredOutputs is the converter's best discovery of what the tool
	// ACTUALLY produced — the output set the GENERIC genrule fallback would
	// declare: the genrule's `outs` on the custom-command / standalone paths, or
	// the on-disk enumeration under the tool's output directory on the
	// execute_process path. Unlike Outs (a convention cross-check), it carries no
	// derivation assumption — feed it to a recognizer whose tool derives its
	// outputs from the INPUT CONTENTS (so no fixed naming convention predicts
	// them): Lower can return this set verbatim, a subset, or a transformed set
	// as DerivedOutputs / its rule's outs. It's in the SAME frame as this path's
	// outputs (package-relative on the custom-command path, output-dir-relative
	// on the execute_process path — matching Outs / DerivedOutputs respectively).
	// Empty when the front-end couldn't discover an output set.
	DiscoveredOutputs []string
	// Pkg is the Bazel package path the codegen lives in.
	Pkg string
	// ProtoDeps are the already-resolved proto_library labels for this input's
	// transitive `import`s (computed by the dispatch via protoImportClosure +
	// the package layout). The proto recognizer threads them onto proto_library
	// deps; empty for an import-free proto.
	ProtoDeps []string
	// SiblingCppProto is set by the dispatch when ANOTHER protoc --cpp_out call
	// for this same .proto exists in the package — so a grpc-ONLY call can
	// reference the proto_library + cc_proto_library that sibling emits instead
	// of re-emitting (and double-producing) them. See grpcOnlyRecognizer.
	SiblingCppProto bool
}

// Result is what a recognizer emits in place of the generic genrule: the
// native rule target(s), and the label(s) a consumer of the generated outputs
// should depend on (so the dispatch can rewire `#include`-driven consumer deps).
type Result struct {
	Targets      []ir.Target
	ConsumerDeps []string
	// DerivedOutputs is the package-relative output set the recognizer derives
	// from the tool convention (protoc `foo.proto` → `foo.pb.{cc,h}`). The
	// custom-command paths already have cmake's recorded outputs and ignore
	// this; the execute_process path — where the outputs aren't recorded in the
	// argv (protoc `--cpp_out=DIR`) — uses it as the OUTPUT AUTHORITY's supplied
	// set, corroborated against on-disk + codemodel evidence by the caller.
	DerivedOutputs []string
	// SubPackage is the element-relative directory the native rule(s) should be
	// placed in (the package owning the codegen output). "" lets the dispatch
	// fall back to the output's dir. The protoc recognizer sets it to the
	// .proto's own directory so basename srcs resolve AND a rebased
	// `--proto_path` (proto under a sub-dir, output named relative to the root)
	// places the rule where the .proto actually lives, paired with
	// strip_import_prefix so the import path stays proto_path-relative.
	SubPackage string
}

// Recognizer maps a recovered codegen custom-command to the idiomatic
// native Bazel rule(s) — the registry's extensibility seam (ROADMAP #632).
// Adding a tool (flatc/thrift/moc/…) is implementing one of these and
// registering it; no native ir.Kind / emit path per tool (that's KindNativeRule).
type Recognizer interface {
	// Name identifies the recognizer (diagnostics).
	Name() string
	// Match reports whether this recognizer handles the command, keyed on the
	// DRIVER tool + argv shape (not the input file extension).
	Match(cmd Command) bool
	// Lower emits the native rule(s). A non-nil error means "recognized the tool
	// but this invocation is non-standard" (e.g. the derived outputs don't match
	// what cmake recorded) — the dispatch then REFUSES under --fidelity=strict or
	// FALLS BACK to the generic genrule under best-effort (additive-only).
	Lower(cmd Command) (Result, error)
}

// Registry returns the ordered recognizer list for a dispatch: the
// embedded built-in .star recognizers (protoc / grpc), with operator-supplied
// `extra` recognizers (loaded from --recognizers) applied as OVERRIDES — an
// operator recognizer with the same Name() REPLACES the built-in in place,
// otherwise it appends after. First Match wins; no match → the generic
// (hermetic) genrule path. (The built-in matches are mutually exclusive, so
// their relative order is immaterial.)
func Registry(extra []Recognizer) []Recognizer {
	out := append([]Recognizer(nil), Builtin()...)
	byName := map[string]int{}
	for i, r := range out {
		byName[r.Name()] = i
	}
	for _, e := range extra {
		if i, ok := byName[e.Name()]; ok {
			out[i] = e // operator shadows the built-in of the same name
		} else {
			byName[e.Name()] = len(out)
			out = append(out, e)
		}
	}
	return out
}

// outputsConsistent checks that the recognizer's derived output basenames
// match what cmake recorded (basename set equality). A mismatch — cmake recorded
// an output the tool's convention doesn't predict, or vice versa — signals a
// non-standard invocation the recognizer must decline.
func outputsConsistent(recorded, derived []string) error {
	rset := map[string]bool{}
	for _, o := range recorded {
		rset[filepath.Base(o)] = true
	}
	dset := map[string]bool{}
	for _, o := range derived {
		dset[filepath.Base(o)] = true
	}
	for d := range dset {
		if !rset[d] {
			return fmt.Errorf("derived output %q not in cmake-recorded outputs %v", d, recorded)
		}
	}
	for r := range rset {
		if !dset[r] {
			return fmt.Errorf("cmake-recorded output %q not predicted by the tool convention %v", r, derived)
		}
	}
	return nil
}

// Recognize has the first recognizer that claims a command lower it. The result
// tells whether there is one. If so, an error means that the invocation is not a
// standard one, which is up to the caller to deal with.
func Recognize(extra []Recognizer, cmd Command) (Result, bool, error) {
	for _, r := range Registry(extra) {
		if r.Match(cmd) {
			res, err := r.Lower(cmd)
			return res, true, err
		}
	}
	return Result{}, false, nil
}
