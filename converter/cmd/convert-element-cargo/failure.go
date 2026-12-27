package main

import "github.com/sstriker/buildstream-bazel/converter/internal/failure"

// Tier-1 failure codes of this converter. See docs/failure-schema.md.
const (
	cargoFailed             failure.Code = "cargo-failed"
	unsupportedCargoPackage failure.Code = "unsupported-cargo-package"
	unsupportedCargoTarget  failure.Code = "unsupported-cargo-target"
)
