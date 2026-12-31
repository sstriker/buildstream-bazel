// Package toolchainfeature decides which raw compile/link flags become
// features of a cc_toolchain. lower.liftRawFeatureFlags walks each target's
// Copts/Linkopts, removes matching flags, and adds the feature name to
// ir.Target.Features so the cc_toolchain owns the flag set uniformly. The
// rewrite gates through RewriteFeature — a subset that only rewrites flags a
// cc_toolchain actually backs — so the lift can never silently drop a flag onto
// a feature no toolchain implements. The mapping from flags to features is
// internal/toolchainfeature, which bazelidiom.Audit shares.
package toolchainfeature

import (
	"github.com/sstriker/buildstream-bazel/converter/internal/toolchain"
	flags "github.com/sstriker/buildstream-bazel/internal/toolchainfeature"
)

// BackedFeatures builds a lift gate set from a toolchain's declared feature
// vocabulary: the given feature names plus the built-in `pic` (which every
// cc_toolchain, including bazel's autodetected default, defines — so it's
// always liftable even when a toolchain's feature() list doesn't name it).
//
// Operators get their toolchain's vocabulary from toolchainscan.ParseDeclared
// (parsing their cc_toolchain_config.bzl) and pass it here; the converter's own
// generated vocabulary feeds defaultBackedFeatures below.
func BackedFeatures(featureNames []string) map[string]bool {
	m := map[string]bool{"pic": true}
	for _, n := range featureNames {
		m[n] = true
	}
	return m
}

// defaultBackedFeatures gates the lift when the operator doesn't point it at
// their own toolchain: the converter's generated cc_toolchain vocabulary
// (toolchain.GeneratedFeatures — the same set bazeltoolchain emits feature()
// blocks for, so the lift and the emitted toolchain can't drift) plus pic.
var defaultBackedFeatures = BackedFeatures(generatedFeatureNames())

func generatedFeatureNames() []string {
	g := toolchain.GeneratedFeatures()
	out := make([]string, len(g))
	for i, f := range g {
		out[i] = string(f)
	}
	return out
}

// RewriteFeature returns the feature name the lift may safely rewrite the given
// raw flag to under the converter's GENERATED toolchain vocabulary, or "" to
// leave it a raw copt/linkopt. Equivalent to RewriteFeatureWith(flag, nil).
func RewriteFeature(flag string) string {
	return RewriteFeatureWith(flag, nil)
}

// RewriteFeatureWith is RewriteFeature gated on a caller-supplied backed-feature
// set (build it with BackedFeatures) — typically the operator's REAL toolchain
// vocabulary, enumerated from their Starlark by toolchainscan. A nil set falls
// back to defaultBackedFeatures (the generated toolchain).
//
// Why a gate at all: a target's `features` attr is static, and Bazel silently
// ignores a feature its resolved cc_toolchain doesn't define — so rewriting a
// flag onto an unbacked feature drops it. Gating on the actual toolchain's
// vocabulary keeps the rewrite faithful. (Across multiple targetable
// toolchains the safe set is their INTERSECTION, since any of them may resolve;
// the caller is responsible for intersecting before calling.)
func RewriteFeatureWith(flag string, backed map[string]bool) string {
	if backed == nil {
		backed = defaultBackedFeatures
	}
	if f := flags.Feature(flag); backed[f] {
		return f
	}
	return ""
}
