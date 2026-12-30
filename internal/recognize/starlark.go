package recognize

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
	"go.starlark.net/syntax"

	"github.com/sstriker/buildstream-bazel/converter/ir"
)

// This file lets operators add codegen recognizers WITHOUT recompiling the
// converter: a recognizer is a Starlark file (`*.star`) defining two
// functions, loaded at startup via --recognizers and appended to the registry.
//
//	def match(cmd):  # cmd.driver, cmd.args, cmd.srcs, cmd.outs, cmd.pkg, cmd.proto_deps, cmd.discovered_outputs, cmd.sibling_cpp_proto
//	    return cmd.driver.startswith("protoc") and \
//	           any([a.startswith("--cpp_out") for a in cmd.args])
//
//	def lower(cmd):
//	    base = cmd.srcs[0].rsplit("/", 1)[-1][:-len(".proto")]
//	    return result(
//	        targets = [
//	            native_rule("proto_library", base + "_proto",
//	                        load_from = "@protobuf//bazel:proto_library.bzl",
//	                        attrs = {"srcs": [base + ".proto"], "visibility": ["//visibility:public"]}),
//	            native_rule("cc_proto_library", base + "_cc_proto",
//	                        load_from = "@protobuf//bazel:cc_proto_library.bzl",
//	                        attrs = {"deps": [":" + base + "_proto"], "visibility": ["//visibility:public"]}),
//	        ],
//	        consumer_deps = [":" + base + "_cc_proto"],
//	        derived_outputs = [base + ".pb.cc", base + ".pb.h"],
//	    )
//
// Starlark is deterministic and I/O-free, so a recognizer can't read the
// filesystem or otherwise break hermeticity — it can only inspect the command
// it's handed and return rule data. The output-authority cross-check stays
// FIRST-PARTY: the script declares derived_outputs and the Go host validates
// them against cmake's recorded outputs (outputsConsistent), so a buggy
// or non-standard script declines to the genrule fallback, never corrupts the
// build.
//
// The builtins are: native_rule(...) for a tool that maps to a rules_X macro,
// genrule(name, cmd, outs, srcs=, tools=) for a tool that has NO native rule (a
// stdout generator — `tool in > $@` — the shape the execute_process OUTPUT_FILE
// recognition needs), and result(...) to bundle them.

// Load compiles each path into a Recognizer. Paths
// are .star files (resolve a glob/dir to file paths before calling). A compile
// error (syntax, or a missing match/lower function) is returned, not swallowed
// — an operator's broken recognizer should fail loudly at startup.
func Load(paths []string) ([]Recognizer, error) {
	var out []Recognizer
	for _, p := range paths {
		src, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("recognizer %q: %w", p, err)
		}
		r, err := compileStarlarkRecognizer(p, src)
		if err != nil {
			return nil, err
		}
		if r.match == nil {
			return nil, fmt.Errorf("recognizer %q: missing a top-level match(cmd) function", p)
		}
		out = append(out, r)
	}
	return out, nil
}

var starlarkFileOptions = &syntax.FileOptions{}

func compileStarlarkRecognizer(path string, src []byte) (*starlarkRecognizer, error) {
	predeclared := starlark.StringDict{
		"native_rule": starlark.NewBuiltin("native_rule", starlarkNativeRule),
		"genrule":     starlark.NewBuiltin("genrule", starlarkGenrule),
		"result":      starlark.NewBuiltin("result", starlarkResult),
		"options":     starlark.NewBuiltin("options", starlarkOptions),
		"writes":      starlark.NewBuiltin("writes", starlarkWrites),
	}
	thread := &starlark.Thread{Name: "recognizer-load:" + path}
	globals, err := starlark.ExecFileOptions(starlarkFileOptions, thread, path, src, predeclared)
	if err != nil {
		return nil, fmt.Errorf("recognizer %q: %w", path, err)
	}
	name := strings.TrimSuffix(filepath.Base(path), ".star")
	standIn, _ := globals["stand_in"].(starlark.Callable)
	if standIn != nil && globals["match"] == nil && globals["lower"] == nil {
		return &starlarkRecognizer{name: name, standIn: standIn}, nil
	}
	matchFn, ok := globals["match"].(starlark.Callable)
	if !ok {
		return nil, fmt.Errorf("recognizer %q: missing a top-level match(cmd) function", path)
	}
	lowerFn, ok := globals["lower"].(starlark.Callable)
	if !ok {
		return nil, fmt.Errorf("recognizer %q: missing a top-level lower(cmd) function", path)
	}
	return &starlarkRecognizer{
		name:    name,
		match:   matchFn,
		lower:   lowerFn,
		standIn: standIn,
	}, nil
}

// starlarkRecognizer adapts a compiled .star (its match/lower functions) to the
// Go Recognizer interface — the ONE internal contract both built-in and
// operator recognizers share.
type starlarkRecognizer struct {
	name  string
	match starlark.Callable
	lower starlark.Callable
	// standIn is only for StandIn. If there is nothing but that, the others
	// are nil, and it isn't in the registry.
	standIn starlark.Callable
}

func (r *starlarkRecognizer) Name() string { return "starlark:" + r.name }

func (r *starlarkRecognizer) Match(cmd Command) bool {
	thread := &starlark.Thread{Name: "recognizer-match:" + r.name}
	v, err := starlark.Call(thread, r.match, starlark.Tuple{commandToStarlark(cmd)}, nil)
	if err != nil {
		// A script error in match declines (the safe, non-regressing choice):
		// the command falls through to the next recognizer / the genrule.
		return false
	}
	return bool(v.Truth())
}

func (r *starlarkRecognizer) Lower(cmd Command) (Result, error) {
	thread := &starlark.Thread{Name: "recognizer-lower:" + r.name}
	v, err := starlark.Call(thread, r.lower, starlark.Tuple{commandToStarlark(cmd)}, nil)
	if err != nil {
		return Result{}, fmt.Errorf("starlark recognizer %q: lower: %w", r.name, err)
	}
	return resultFromStarlark(cmd, v)
}

// commandToStarlark exposes a Command to the script as a struct.
func commandToStarlark(cmd Command) starlark.Value {
	return starlarkstruct.FromStringDict(starlarkstruct.Default, starlark.StringDict{
		"driver":             starlark.String(cmd.Driver),
		"args":               stringsToStarlark(cmd.Args),
		"srcs":               stringsToStarlark(cmd.Srcs),
		"outs":               stringsToStarlark(cmd.Outs),
		"pkg":                starlark.String(cmd.Pkg),
		"proto_deps":         stringsToStarlark(cmd.ProtoDeps),
		"discovered_outputs": stringsToStarlark(cmd.DiscoveredOutputs),
		"sibling_cpp_proto":  starlark.Bool(cmd.SiblingCppProto),
	})
}

func stringsToStarlark(xs []string) *starlark.List {
	elems := make([]starlark.Value, len(xs))
	for i, x := range xs {
		elems[i] = starlark.String(x)
	}
	return starlark.NewList(elems)
}

// starlarkNativeRule is the `native_rule(kind, name, load_from=, load_symbol=,
// attrs={})` builtin — a typed constructor returning a struct the host converts
// to an ir.Target{Kind: KindNativeRule}.
func starlarkNativeRule(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var kind, name, loadFrom, loadSymbol string
	var attrs starlark.Value
	if err := starlark.UnpackArgs(b.Name(), args, kwargs,
		"kind", &kind, "name", &name,
		"load_from?", &loadFrom, "load_symbol?", &loadSymbol, "attrs?", &attrs); err != nil {
		return nil, err
	}
	if attrs == nil {
		attrs = starlark.NewDict(0)
	}
	return starlarkstruct.FromStringDict(starlarkstruct.Default, starlark.StringDict{
		"_construct":  starlark.String("native_rule"),
		"kind":        starlark.String(kind),
		"name":        starlark.String(name),
		"load_from":   starlark.String(loadFrom),
		"load_symbol": starlark.String(loadSymbol),
		"attrs":       attrs,
	}), nil
}

// starlarkGenrule is the `genrule(name, cmd, outs, srcs=[], tools=[])` builtin —
// a typed constructor for a raw ir.KindGenrule target, for a recognizer whose
// tool has NO native Bazel rule (chiefly a STDOUT generator: `tool $(SRCS) > $@`,
// the execute_process OUTPUT_FILE shape). `cmd` is the genrule shell command
// (Bazel make-vars: $(SRCS)/$(location …)/$@), `outs` the produced files, `srcs`
// the input labels, `tools` executable tool labels. Returns a struct the host
// converts to ir.Target{Kind: KindGenrule}. Complements native_rule for tools
// that DO map to a rules_X macro.
func starlarkGenrule(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var name, cmd string
	var outs, srcs, tools starlark.Value
	if err := starlark.UnpackArgs(b.Name(), args, kwargs,
		"name", &name, "cmd", &cmd, "outs", &outs, "srcs?", &srcs, "tools?", &tools); err != nil {
		return nil, err
	}
	norm := func(v starlark.Value) starlark.Value {
		if v == nil {
			return starlark.NewList(nil)
		}
		return v
	}
	return starlarkstruct.FromStringDict(starlarkstruct.Default, starlark.StringDict{
		"_construct": starlark.String("genrule"),
		"name":       starlark.String(name),
		"cmd":        starlark.String(cmd),
		"outs":       norm(outs),
		"srcs":       norm(srcs),
		"tools":      norm(tools),
	}), nil
}

// starlarkResult is the `result(targets, consumer_deps=, derived_outputs=)`
// builtin returning the struct a recognizer's lower() must return.
func starlarkResult(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var targets, consumerDeps, derivedOutputs starlark.Value
	var subPackage string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs,
		"targets", &targets, "consumer_deps?", &consumerDeps, "derived_outputs?", &derivedOutputs,
		"sub_package?", &subPackage); err != nil {
		return nil, err
	}
	norm := func(v starlark.Value) starlark.Value {
		if v == nil {
			return starlark.NewList(nil)
		}
		return v
	}
	return starlarkstruct.FromStringDict(starlarkstruct.Default, starlark.StringDict{
		"targets":         norm(targets),
		"consumer_deps":   norm(consumerDeps),
		"derived_outputs": norm(derivedOutputs),
		"sub_package":     starlark.String(subPackage),
	}), nil
}

// resultFromStarlark converts a lower() return value into a Result and
// runs the FIRST-PARTY output-authority cross-check: the script's
// derived_outputs must agree with cmake's recorded outputs, else this is a
// non-standard invocation and we return an error (→ genrule fallback / strict
// refusal), exactly as a built-in recognizer does.
func resultFromStarlark(cmd Command, v starlark.Value) (Result, error) {
	st, ok := v.(*starlarkstruct.Struct)
	if !ok {
		return Result{}, fmt.Errorf("lower() must return result(...), got %s", v.Type())
	}
	targetsV, err := st.Attr("targets")
	if err != nil {
		return Result{}, fmt.Errorf("result missing targets: %w", err)
	}
	targets, err := starlarkTargets(targetsV)
	if err != nil {
		return Result{}, err
	}
	if len(targets) == 0 {
		return Result{}, fmt.Errorf("result declared no targets")
	}
	consumer, err := goStringList(attrOrNone(st, "consumer_deps"))
	if err != nil {
		return Result{}, fmt.Errorf("consumer_deps: %w", err)
	}
	derived, err := goStringList(attrOrNone(st, "derived_outputs"))
	if err != nil {
		return Result{}, fmt.Errorf("derived_outputs: %w", err)
	}
	if len(derived) == 0 {
		return Result{}, fmt.Errorf("result must declare derived_outputs for the output-authority cross-check")
	}
	// Same output-authority policy as the built-in recognizers: when cmake
	// RECORDED the outputs (the custom-command paths), validate the script's
	// derived set against them; when it didn't (the execute_process
	// `--cpp_out=DIR` shape passes empty Outs), the script SUPPLIES the set and
	// the caller corroborates it against on-disk + codemodel evidence.
	if len(cmd.Outs) > 0 {
		if err := outputsConsistent(cmd.Outs, derived); err != nil {
			return Result{}, err
		}
	}
	// sub_package (optional): the element-relative dir the rule(s) should land in
	// — the .proto's own dir for protoc (so basename srcs resolve and cross-package
	// imports line up). Empty leaves placement to the output's dir, as before.
	subPkg, _ := starlark.AsString(attrOrNone(st, "sub_package"))
	return Result{Targets: targets, ConsumerDeps: consumer, DerivedOutputs: derived, SubPackage: subPkg}, nil
}

func starlarkTargets(v starlark.Value) ([]ir.Target, error) {
	items, err := goValueList(v)
	if err != nil {
		return nil, fmt.Errorf("targets: %w", err)
	}
	out := make([]ir.Target, 0, len(items))
	for _, item := range items {
		t, err := starlarkTarget(item)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

func starlarkTarget(v starlark.Value) (ir.Target, error) {
	st, ok := v.(*starlarkstruct.Struct)
	if !ok {
		return ir.Target{}, fmt.Errorf("each target must be native_rule(...) or genrule(...), got %s", v.Type())
	}
	// _construct is the public discriminator of the Starlark target contract.
	// When present it MUST be a known constructor: dispatch genrule here, let
	// native_rule fall through to the handling below, and reject any other value
	// with a clear error rather than a confusing downstream "kind" complaint. A
	// present-but-non-string _construct is likewise surfaced directly. An absent
	// _construct (st.Attr errors) falls through (legacy bare native_rule struct).
	if _, attrErr := st.Attr("_construct"); attrErr == nil {
		c, err := structStr(st, "_construct")
		if err != nil {
			return ir.Target{}, err
		}
		switch c {
		case "genrule":
			return starlarkGenruleTarget(st)
		case "native_rule":
			// fall through to the native_rule handling below
		default:
			return ir.Target{}, fmt.Errorf("unknown target constructor _construct=%q (expected native_rule or genrule)", c)
		}
	}
	kind, err := structStr(st, "kind")
	if err != nil {
		return ir.Target{}, err
	}
	name, err := structStr(st, "name")
	if err != nil {
		return ir.Target{}, err
	}
	if kind == "" || name == "" {
		return ir.Target{}, fmt.Errorf("native_rule requires a non-empty kind and name")
	}
	loadFrom, _ := structStr(st, "load_from")
	loadSymbol, _ := structStr(st, "load_symbol")
	attrs, err := attrsFromStarlark(attrOrNone(st, "attrs"))
	if err != nil {
		return ir.Target{}, fmt.Errorf("native_rule %q: %w", name, err)
	}
	return ir.Target{
		Name: name, Kind: ir.KindNativeRule,
		NativeRule: &ir.NativeRuleSpec{Kind: kind, LoadFrom: loadFrom, LoadSymbol: loadSymbol, Attrs: attrs},
	}, nil
}

// starlarkGenruleTarget converts a genrule(...) struct into an
// ir.Target{Kind: KindGenrule}.
func starlarkGenruleTarget(st *starlarkstruct.Struct) (ir.Target, error) {
	name, err := structStr(st, "name")
	if err != nil {
		return ir.Target{}, err
	}
	// A present-but-non-string cmd is a type error worth surfacing directly; an
	// absent cmd leaves cmd=="" for the required-fields check below (the friendlier
	// "requires a non-empty name and cmd" message).
	cmd, cmdErr := structStr(st, "cmd")
	if cmdErr != nil {
		if _, attrErr := st.Attr("cmd"); attrErr == nil {
			return ir.Target{}, fmt.Errorf("genrule %q cmd: %w", name, cmdErr)
		}
	}
	if name == "" || cmd == "" {
		return ir.Target{}, fmt.Errorf("genrule requires a non-empty name and cmd")
	}
	outs, err := goStringList(attrOrNone(st, "outs"))
	if err != nil {
		return ir.Target{}, fmt.Errorf("genrule %q outs: %w", name, err)
	}
	if len(outs) == 0 {
		return ir.Target{}, fmt.Errorf("genrule %q must declare outs", name)
	}
	srcs, err := goStringList(attrOrNone(st, "srcs"))
	if err != nil {
		return ir.Target{}, fmt.Errorf("genrule %q srcs: %w", name, err)
	}
	tools, err := goStringList(attrOrNone(st, "tools"))
	if err != nil {
		return ir.Target{}, fmt.Errorf("genrule %q tools: %w", name, err)
	}
	// Normalize paths to forward slashes so emitted BUILD labels stay stable
	// across platforms, matching how the rest of the lowerer emits paths.
	return ir.Target{
		Name: name, Kind: ir.KindGenrule,
		GenruleCmd: cmd, GenruleOuts: toSlashAll(outs), Srcs: toSlashAll(srcs), GenruleTools: toSlashAll(tools),
		Visibility: []string{"//visibility:private"},
	}, nil
}

// attrsFromStarlark converts a Starlark dict (attr name -> string | list of
// strings) to []ir.NativeAttr, preserving insertion order for byte-stability.
func attrsFromStarlark(v starlark.Value) ([]ir.NativeAttr, error) {
	if isNoneOrNil(v) {
		return nil, nil
	}
	d, ok := v.(*starlark.Dict)
	if !ok {
		return nil, fmt.Errorf("attrs must be a dict, got %s", v.Type())
	}
	var out []ir.NativeAttr
	for _, item := range d.Items() {
		key, ok := starlark.AsString(item[0])
		if !ok {
			return nil, fmt.Errorf("attr name must be a string, got %s", item[0].Type())
		}
		if bv, ok := item[1].(starlark.Bool); ok {
			// A bare-identifier attr (grpc_only = True) → NativeAttr.Ident, which
			// the emitter renders unquoted. cc_grpc_library needs this.
			ident := "False"
			if bool(bv) {
				ident = "True"
			}
			out = append(out, ir.NativeAttr{Name: key, Ident: ident})
			continue
		}
		if s, ok := stringValue(item[1]); ok {
			out = append(out, ir.NativeAttr{Name: key, Str: s})
			continue
		}
		list, err := goStringList(item[1])
		if err != nil {
			return nil, fmt.Errorf("attr %q must be a bool, string, or list of strings: %w", key, err)
		}
		out = append(out, ir.NativeAttr{Name: key, List: list})
	}
	return out, nil
}

// --- small Starlark<->Go helpers ---

func attrOrNone(st *starlarkstruct.Struct, field string) starlark.Value {
	v, err := st.Attr(field)
	if err != nil {
		return starlark.None
	}
	return v
}

func structStr(st *starlarkstruct.Struct, field string) (string, error) {
	v, err := st.Attr(field)
	if err != nil {
		return "", err
	}
	s, ok := starlark.AsString(v)
	if !ok {
		return "", fmt.Errorf("%s must be a string, got %s", field, v.Type())
	}
	return s, nil
}

func isNoneOrNil(v starlark.Value) bool {
	if v == nil {
		return true
	}
	_, none := v.(starlark.NoneType)
	return none
}

// stringValue returns the Go string of a Starlark STRING (not other stringable
// values), so attrsFromStarlark can distinguish a scalar attr from a list.
func stringValue(v starlark.Value) (string, bool) {
	s, ok := v.(starlark.String)
	return string(s), ok
}

func goValueList(v starlark.Value) ([]starlark.Value, error) {
	if isNoneOrNil(v) {
		return nil, nil
	}
	// A Starlark string/bytes is Iterable (over its chars/bytes), so a scalar like
	// outs = "gen.h" would silently split into ['g','e','n',...] instead of the
	// intended ["gen.h"]. Reject it so this API mistake fails fast and clearly.
	switch v.(type) {
	case starlark.String, starlark.Bytes:
		return nil, fmt.Errorf("expected a list, got a scalar %s (wrap it in a list, e.g. [%s])", v.Type(), v.String())
	}
	iter, ok := v.(starlark.Iterable)
	if !ok {
		return nil, fmt.Errorf("expected a list, got %s", v.Type())
	}
	it := iter.Iterate()
	defer it.Done()
	var out []starlark.Value
	var x starlark.Value
	for it.Next(&x) {
		out = append(out, x)
	}
	return out, nil
}

func goStringList(v starlark.Value) ([]string, error) {
	items, err := goValueList(v)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(items))
	for _, x := range items {
		s, ok := starlark.AsString(x)
		if !ok {
			return nil, fmt.Errorf("expected string, got %s", x.Type())
		}
		out = append(out, s)
	}
	return out, nil
}

// toSlashAll normalizes every element to forward slashes (filepath.ToSlash) so
// genrule paths from Starlark strings emit stable Bazel labels across platforms.
func toSlashAll(in []string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = filepath.ToSlash(s)
	}
	return out
}
