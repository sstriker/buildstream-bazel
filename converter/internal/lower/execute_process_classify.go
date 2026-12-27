package lower

import (
	"regexp"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/shadow"
	"github.com/sstriker/buildstream-bazel/internal/sliceutil"
)

// Bucket is the per-execute_process classification label that
// drives the lifter's per-call decision: which calls translate
// to a Bazel genrule (CMakeE, FileProducing) vs which fail
// Tier-1 with unsupported-execute-process (Stamp, Probe,
// Refuse). The string values match the Reason facet emitted
// in failure.json so orchestrator triage can dedupe by bucket.
type Bucket string

const (
	// BucketCMakeE marks calls whose first COMMAND clause
	// invokes one of cmake's portable -E builtins from a
	// recognized op set. cmake's -E ops are deterministic file
	// operations (copy, touch, make_directory, etc.) with known
	// IO contracts, so the lifter can translate them to native
	// Bazel idioms without losing semantics.
	BucketCMakeE Bucket = "cmake-e"

	// BucketFileProducing marks calls that declare an
	// OUTPUT_FILE redirect — a strong signal the call's purpose
	// is "produce this file at configure time." The lifter
	// hoists these to build-time genrules with the original
	// argv as cmd, OutputFile as $@. The hoist moves work from
	// configure-time to build-time, which is a behaviour
	// change — the lifter tags the genrule
	// cmake-codegen-execute-process-hoisted so downstream
	// audits can flag the move for reviewer attention.
	BucketFileProducing Bucket = "file-producing"

	// BucketStamp marks calls that look like a version-stamp
	// query (git/hg/svn rev-parse / describe etc.) writing
	// back to OutputVariable. The textbook Bazel analog is a
	// repository_ctx.execute() repo rule producing a generated
	// .bzl table — that infrastructure isn't built yet, so
	// v1 refuses these with a typed Tier-1 failure pointing
	// owners at the design recipe.
	BucketStamp Bucket = "stamp"

	// BucketProbe marks calls that look like a host/toolchain
	// probe (uname, gcc --version, pkg-config --modversion etc.)
	// writing back to OutputVariable. These should fold into
	// select() over @platforms config_settings; v1 refuses
	// them rather than guessing at the right platform mapping.
	BucketProbe Bucket = "probe"

	// BucketNestedCMake marks a configure-time NESTED cmake build —
	// `${CMAKE_COMMAND} -S <src> -B <build>` (configure), `cmake
	// --build <build>`, or `cmake --install <build>` — the
	// superbuild-at-configure idiom: the outer configure bootstraps a
	// sub-project whose artifacts the outer targets then consume.
	// RESULT_VARIABLE capture is allowed (exit-status-as-answer, the
	// idiom's standard error check). The lift is a dedicated warm
	// second pass: stage File API queries into the nested build dir,
	// re-configure (the execute_process re-runs and the nested cmake
	// writes a codemodel reply), then recursively lower the nested
	// reply and merge its targets into the outer package — see
	// lowerNestedBuilds.
	BucketNestedCMake Bucket = "nested-cmake"

	// BucketRefuse is the typed-refusal bucket: calls whose
	// shape is recognized as unliftable for a specific reason
	// (multi-COMMAND pipeline, malformed argv, unsupported
	// cmake -E op, opaque non-builtin driver without
	// OUTPUT_FILE, etc.). Phase 4 collapsed the historical
	// BucketUnknown fall-through into this typed bucket; every
	// refusal now carries a specific Reason naming the
	// structural feature that prevents lifting, not a catch-all
	// "no recognized lift pattern". The bucket value retains
	// the historical `unknown` string for failure.json triage
	// continuity — orchestrator dedup keys built against the
	// pre-Phase-4 schema continue to match unchanged.
	BucketRefuse Bucket = "unknown"

	// BucketUnknown is the pre-Phase-4 alias for BucketRefuse.
	// Kept as an alias so external orchestrators referencing the
	// constant by name keep building; new call sites prefer
	// BucketRefuse for clarity.
	BucketUnknown = BucketRefuse
)

// ClassifyResult is the typed verdict returned by Classify for
// one execute_process call. Reason is a short human-readable
// phrase paired with Bucket for failure.json triage and
// genrule tag suffixes; CMakeEOp is set only when
// Bucket==BucketCMakeE and carries the canonical lowercase op
// name (copy / touch / etc.) the lifter will translate.
type ClassifyResult struct {
	Bucket   Bucket
	Reason   string
	CMakeEOp string
}

// supportedCMakeEOps is the v1 allow-list of cmake -E
// operations the lifter knows how to translate to a Bazel
// genrule with declared inputs and outputs. Entries map the op
// name to a one-line description; the description is surfaced
// in the unsupported-op refusal reason so operators see at a
// glance which ops the v1 lifter covers and what they do.
//
// v1 starts intentionally small; widening the set is a
// follow-on commit that adds the per-op translator + a
// fixture. cmake-internal trace events (which can use any op)
// are filtered upstream by the inSourceTree gate, so the
// allow-list only has to cover what real-world projects put in
// their CMakeLists.txt.
var supportedCMakeEOps = map[string]string{
	"copy":                        "copy a single file",
	"copy_if_different":           "copy a single file (no-op if dst is byte-identical)",
	"copy_directory":              "copy a directory's contents recursively",
	"copy_directory_if_different": "copy a directory's contents recursively (skip byte-identical files)",
	"create_symlink":              "create a symlink (lifted as a copy under Bazel's hermetic action model — same path semantics, no symlink/copy distinction at action time)",
	"rename":                      "rename a file/directory (lifted as a copy; the source-side removal has no hermetic analog)",
	"touch":                       "create an empty file",
	"configure_file":              "@VAR@/${VAR}/#cmakedefine substitution from input template",
	"make_directory":              "create a directory (benign no-op — no Bazel output to anchor)",
	"remove":                      "delete files (benign no-op — fresh sandbox per action)",
	"remove_directory":            "delete a directory (benign no-op — fresh sandbox per action)",
	"compare_files":               "byte-compare two files (exit-status probe; its consequence is already materialized in the recovered configure outputs)",
	"true":                        "exit 0 (benign no-op)",
	"false":                       "exit 1 (benign no-op — the configure already took the branch)",
	"sleep":                       "configure-time delay (benign no-op)",
	"capabilities":                "print cmake capabilities JSON (console probe)",
	"environment":                 "print the environment (console probe)",
}

// noopExecuteProcessOps names the CMakeEOp values that recover to a
// benign no-op: a configure-time filesystem side-effect that produces
// no consumable Bazel output to anchor a genrule on. `make_directory`
// / `mkdir` create a directory, but a bare directory isn't a genrule
// `out` — the files later written into it are recovered by their own
// calls, each of which already `mkdir -p "$(dirname "$@")"`. `remove`
// / `remove_directory` / `rm` / `rmdir` delete files, which has no
// build-time analog (every Bazel action runs in a fresh sandbox). The
// lifter skips these (no genrule, no refusal) rather than dropping the
// whole element into the round-2 fallback over a side-effect that
// can't lose a real compile input.
var noopExecuteProcessOps = map[string]bool{
	// Exit-status / console probes: the answer steered the configure,
	// whose consequence is already materialized in the codemodel and
	// recovered outputs this same conversion consumes — the probe
	// doctrine (see recoverProbeOrStampCall's header).
	"compare_files":    true,
	"true":             true,
	"false":            true,
	"sleep":            true,
	"capabilities":     true,
	"environment":      true,
	"console_noop":     true,
	"tar_list":         true, // cmake -E tar tf: stdout listing, no artifact
	"make_directory":   true,
	"remove":           true,
	"remove_directory": true,
	"mkdir":            true,
	"rm":               true,
	"rmdir":            true,
	// Raw filesystem-metadata side effects (issue #376), classified only
	// in their no-output form by the benignNoOutputDrivers arm in Classify.
	// (install copies files and is handled by liftInstall, not here.)
	"chmod": true,
	"chown": true,
	"chgrp": true,
}

// supportedCMakeEOpsList renders the allow-list as a stable,
// human-readable string for the unsupported-op refusal reason:
// `copy (copy a single file), copy_if_different (...), touch
// (...)`. Sort keeps the order stable across runs (Go map
// iteration is randomized).
func supportedCMakeEOpsList() string {
	keys := sliceutil.SortedKeys(supportedCMakeEOps)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + " (" + supportedCMakeEOps[k] + ")"
	}
	return strings.Join(parts, ", ")
}

// copyDrivers names argv[0] basenames the lifter reproduces as
// a copy genrule. v1 covers POSIX `cp`; the lifter (liftCp)
// decides file-vs-directory and symlink-deref from the on-disk
// source. Kept a map (not a bare ==) so widening to `install -m`
// / `rsync` shapes later is a one-line addition.
var copyDrivers = map[string]bool{
	"cp": true,
}

// touchDrivers names argv[0] basenames the lifter reproduces as a
// touch genrule. Raw POSIX `touch` is the exact analog of
// `cmake -E touch`, which we already lift (liftCMakeETouch) — so a
// configure-time `execute_process(COMMAND touch <marker>)` recovers
// to the same empty-file genrule instead of hard-failing the element,
// the same move the raw-`cp` lift makes for `cmake -E copy`. Kept a
// map (like copyDrivers) so a sibling driver is a one-line addition.
var touchDrivers = map[string]bool{
	"touch": true,
}

// symlinkDrivers names argv[0] basenames the lifter reproduces as a
// copy genrule. Raw POSIX `ln` (with or without -s) is the analog of
// `cmake -E create_symlink`, which we already lift as a copy under
// Bazel's hermetic action model — consumers read bytes by path, so
// the link-vs-copy distinction is meaningless at action time. The
// lifter (liftLn) reuses that same create_symlink copy path.
var symlinkDrivers = map[string]bool{
	"ln": true,
}

// renameDrivers names argv[0] basenames the lifter reproduces as a
// copy genrule. Raw POSIX `mv` is the analog of `cmake -E rename`:
// the destination ends up holding the source's bytes, and the
// source-side removal is a configure-time side-effect with no hermetic
// analog (so we copy rather than move). The lifter (liftRenameLike)
// is shared with `cmake -E rename`.
var renameDrivers = map[string]bool{
	"mv": true,
}

// noopDrivers names argv[0] basenames whose raw form is a filesystem
// side-effect with no consumable Bazel output — the raw analogs of the
// no-op `cmake -E` ops (see noopExecuteProcessOps). Classified as
// cmake-e so the lifter can skip them benignly instead of refusing and
// dropping the element into the round-2 fallback.
var noopDrivers = map[string]bool{
	"mkdir": true,
	"rm":    true,
	"rmdir": true,
}

// benignNoOutputDrivers names argv[0] basenames that are pure
// configure-time filesystem METADATA side effects — adjusting permissions
// or ownership (chmod/chown/chgrp) — with no cmake -E equivalent and no
// consumable Bazel output. They never create or copy files, so skipping
// them can't drop a build artifact. Unlike noopDrivers (whose raw form
// maps to a cmake -E no-op), these classify as a benign no-op ONLY when
// every output channel is absent (see Classify): a call that captures any
// writeback variable or stdio redirect falls through to the normal
// classifier so a captured value is never silently dropped. Skipping the
// no-output form (rather than refusing it) keeps a single inert side-effect
// call from dropping the entire package into the round-2 fallback — the
// failure mode reported in issue #376.
//
// `install` is deliberately NOT here: it commonly creates/copies files
// (`install -m755 src dst`), so it can't be a blanket metadata skip. It has
// its own classifier arm + liftInstall, which reproduces the copy when the
// destination is under the build tree and skips only the install-prefix
// staging form (see liftInstall).
var benignNoOutputDrivers = map[string]bool{
	"chmod": true,
	"chown": true,
	"chgrp": true,
}

// executeProcessCapturesOutput reports whether the call captures ANY output
// channel cmake's execute_process supports: every writeback variable
// (OUTPUT_VARIABLE / RESULT_VARIABLE / RESULTS_VARIABLE / ERROR_VARIABLE)
// and every stdout/stderr redirect (OUTPUT_FILE / ERROR_FILE). InputFile is
// a stdin SOURCE, not an output, so it doesn't count. Used to gate the
// benign-no-output skip strictly — if any channel is set, a value could be
// observed downstream and the call must not be silently dropped.
func executeProcessCapturesOutput(call shadow.ExecuteProcessCall) bool {
	return call.OutputVariable != "" ||
		call.ResultVariable != "" ||
		call.ResultsVariable != "" ||
		call.ErrorVariable != "" ||
		call.OutputFile != "" ||
		call.ErrorFile != ""
}

// stampDrivers names argv[0] basenames whose presence
// classifies the call as Stamp regardless of how the output
// is captured. These tools emit a VOLATILE / non-hermetic value
// — a VCS revision (git/hg/svn), a wall-clock timestamp (date),
// or build-machine identity (whoami/id/hostid) — with no
// legitimate code-generation use; hoisting one to a build-time
// genrule would run it on the executor and re-introduce the same
// non-hermeticity the refusal is meant to prevent. Driver name is
// the gate, not OutputVariable / OutputFile presence.
//
// How a stamp var's VALUE is sourced differs by driver (see
// stampStatusKey's driver-aware prefix). The identity/revision
// drivers (git/hg/svn/whoami/id/hostid) record a cache-keyed
// STABLE_ workspace-status key, so a `@GIT_SHA@` header re-reads
// live at build time. `date` records a VOLATILE_ key instead: a
// wall-clock timestamp must not cache-bust, so it routes into
// volatile-status.txt (which Bazel reads but doesn't cache-key) —
// the cmake_configure_file rule reads ctx.version_file when a
// VOLATILE_ key is present.
var stampDrivers = map[string]bool{
	"git":    true,
	"hg":     true,
	"svn":    true,
	"date":   true, // wall-clock timestamp (volatile)
	"whoami": true, // current user (build-machine identity)
	"id":     true, // user / group identity
	"hostid": true, // host identity
}

// strongProbeDrivers names argv[0] basenames whose presence
// classifies the call as Probe regardless of how the output
// is captured. These tools are unambiguously host/toolchain
// probes (uname / hostname / sw_vers / lsb_release etc.);
// they don't generate files. Hoisting them to a build-time
// genrule would re-introduce host-environment leakage.
var strongProbeDrivers = map[string]bool{
	"uname":       true,
	"hostname":    true,
	"sw_vers":     true,
	"lsb_release": true,
}

// dualUseProbeDrivers names argv[0] basenames that CAN be
// host probes but are also legitimate code-generation tools.
// `python3 gen.py ... > out.h` is code generation;
// `python3 -c "import sys; print(sys.version_info[0])"` is a
// probe. Compilers and pkg-config are similar: probe shape
// when capturing toolchain info via OUTPUT_VARIABLE; not
// probe when the call's purpose is to invoke them as build
// tools.
//
// These drivers classify as Probe only when the call shape
// disambiguates (OUTPUT_VARIABLE set without OUTPUT_FILE);
// shapes with OUTPUT_FILE fall through to FileProducing
// (the lifter then hoists the call to a build-time genrule).
var dualUseProbeDrivers = map[string]bool{
	"gcc":        true,
	"g++":        true,
	"clang":      true,
	"clang++":    true,
	"cc":         true,
	"c++":        true,
	"ld":         true,
	"ar":         true,
	"ranlib":     true,
	"ninja":      true,
	"pkg-config": true,
	"python":     true,
	"python3":    true,
	"perl":       true,
	"ruby":       true,
	"node":       true,
}

// shellDrivers names POSIX shell basenames, used to recognize a
// host-detection script invoked as `sh .../config.guess`.
var shellDrivers = map[string]bool{
	"sh":   true,
	"bash": true,
	"dash": true,
	"zsh":  true,
	"ksh":  true,
}

// hostDetectionScripts names GNU host-triple detection scripts. Their
// stdout is the build host's triple — a configure-time host probe that
// produces no build artifact (the triple lands in generated config
// headers, which the converter recovers independently).
var hostDetectionScripts = map[string]bool{
	"config.guess": true,
	"config.sub":   true,
}

// executeProcessRunsHostDetectionScript reports whether argv invokes a
// known host-triple detection script, directly (`./config.guess`) or via
// a shell (`sh .../config.guess`). The indirect case is gated on a shell
// driver so an unrelated call that merely names the script as a data
// argument (e.g. `cp config.guess dst`) doesn't false-match.
func executeProcessRunsHostDetectionScript(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	if hostDetectionScripts[executeProcessDriverBasename(argv[0])] {
		return true
	}
	if shellDrivers[executeProcessDriverBasename(argv[0])] {
		for _, a := range argv[1:] {
			if hostDetectionScripts[executeProcessDriverBasename(a)] {
				return true
			}
		}
	}
	return false
}

// gitLocationFlags names `git rev-parse` flags that query the repository's
// LOCATION / layout (a path or boolean about where the repo lives) rather
// than resolving a revision value. Their output is used at configure time
// (e.g. to depend on the git index for reconfigure) and is never baked into
// a build artifact, so a call made purely of these flags is a benign probe,
// not a value stamp.
var gitLocationFlags = map[string]bool{
	"--git-dir":             true,
	"--git-common-dir":      true,
	"--show-toplevel":       true,
	"--show-cdup":           true,
	"--show-prefix":         true,
	"--is-inside-work-tree": true,
	"--is-inside-git-dir":   true,
	"--absolute-git-dir":    true,
}

// gitRepoLocationQuery reports whether argv is a `git rev-parse` invocation
// made up only of repo-location flags (gitLocationFlags) with NO revision
// operand — i.e. a "where is the repo?" query, not "what revision is HEAD?".
// A non-flag operand (a ref/path like HEAD) means it resolves a revision, so
// it stays a value stamp.
func gitRepoLocationQuery(argv []string) bool {
	if len(argv) < 3 || argv[1] != "rev-parse" {
		return false
	}
	sawLocation := false
	for _, a := range argv[2:] {
		switch {
		case gitLocationFlags[a]:
			sawLocation = true
		case strings.HasPrefix(a, "-"):
			// Another flag (e.g. --quiet) — neutral.
		default:
			// A non-flag operand → revision resolution, not a pure location
			// query.
			return false
		}
	}
	return sawLocation
}

// Classify maps one execute_process call to a Bucket using
// argv-only heuristics — no subprocess execution, no
// filesystem access. Order of checks:
//
//  1. No / multi-COMMAND clauses → Refuse with a specific
//     structural reason (no-COMMAND / multi-COMMAND pipeline /
//     empty-argv).
//  2. cmake -E builtin recognition wins over everything else,
//     even when the call also sets OutputFile (e.g. `cmake -E
//     touch <path>`).
//  3. Stamp / probe DRIVER recognition wins over file-producing
//     classification. A `git rev-parse > out.txt` shape
//     classifies as Stamp, not FileProducing, because hoisting
//     it to a build-time genrule would run the VCS tool on the
//     executor and re-introduce the same non-hermeticity the
//     refusal is meant to prevent. Driver-first classification
//     closes the hole the earlier OutputFile-gated shape left.
//  4. OUTPUT_FILE alone → FileProducing (the call's purpose is
//     "produce this file at configure time"; hoist to a
//     build-time genrule).
//  5. Otherwise → Refuse with a reason that names exactly which
//     lift signal is missing (no OUTPUT_FILE, opaque driver,
//     no captured output channel). Phase 4 collapsed the
//     historical catch-all "no recognized lift pattern" string
//     into per-shape diagnoses so operators see the structural
//     feature blocking the lift, not a black-box refusal.
//
// classifyMultiCommandPipeline classifies an execute_process with more than one
// COMMAND clause. A pipeline whose FIRST stage is a non-hermetic stamp or a
// host/toolchain probe driver is still a stamp/probe — the downstream stages
// only post-process stage 0's output (`c++ --version | head`, `git describe |
// sed`, `uname -m | tr A-Z a-z`); they don't make the call reproducible as a
// genrule, but they don't change that stage 0 is non-hermetic and emits no
// build artifact. Classify by stage 0 so the probe no-OUTPUT_FILE skip / stamp
// handling applies (clears the multi-COMMAND-probe refusal that, e.g., eigen
// hits). Any other pipeline still refuses — we can't reproduce arbitrary stdout
// chaining as a Bazel rule, and a non-probe/stamp pipeline may produce a real
// artifact we'd otherwise silently drop.
func classifyMultiCommandPipeline(call shadow.ExecuteProcessCall, driver string, argv []string) ClassifyResult {
	switch {
	case stampDrivers[driver]:
		return ClassifyResult{
			Bucket: BucketStamp,
			Reason: driver + " is a stamp / non-hermetic driver (pipeline stage 0)" + outputContext(call),
		}
	case strongProbeDrivers[driver]:
		return ClassifyResult{
			Bucket: BucketProbe,
			Reason: driver + " is a host probe driver (pipeline stage 0)" + outputContext(call),
		}
	case executeProcessRunsHostDetectionScript(argv):
		return ClassifyResult{
			Bucket: BucketProbe,
			Reason: "host-triple detection script (config.guess/config.sub) (pipeline stage 0)" + outputContext(call),
		}
	case dualUseProbeDrivers[driver] && call.OutputFile == "" &&
		(call.OutputVariable != "" || call.ResultVariable != ""):
		return ClassifyResult{
			Bucket: BucketProbe,
			Reason: driver + " (pipeline stage 0) writing a capture looks like a host/toolchain probe",
		}
	}
	// An OUTPUT_FILE-bearing pipeline with no stamp/probe stage IS
	// expressible as a Bazel rule: cmake chains stage stdout exactly
	// like a shell pipe and runs stages concurrently, so `a | b > out`
	// reproduces the call. RESULTS_VARIABLE (per-stage exit codes)
	// still refuses below — a live per-stage status capture has no
	// analog (a dead one was cleared before classification).
	if call.OutputFile != "" && call.ResultsVariable == "" && !pipelineHasStampOrProbeStage(call) {
		return ClassifyResult{
			Bucket: BucketFileProducing,
			Reason: "multi-COMMAND pipeline with OUTPUT_FILE (stdout chaining lifts as a shell pipe)",
		}
	}
	return ClassifyResult{
		Bucket: BucketRefuse,
		Reason: "multi-COMMAND pipeline (concurrent stages with stdout chaining)",
	}
}

// isMessage returns whether a call only prints a message, that nothing captures.
func isMessage(argv []string, call shadow.ExecuteProcessCall) bool {
	return isCMakeDriver(argv[0]) && len(argv) > 2 && argv[1] == "-E" && (argv[2] == "echo" || argv[2] == "echo_append") &&
		call.OutputFile == "" && call.ErrorFile == "" && call.OutputVariable == "" && call.ErrorVariable == ""
}

// classifyCMakeEBuiltin recognizes `cmake -E <op>` builtins. Returns (result,
// true) when argv[0] is a cmake driver invoked with `-E` (this overrides
// stamp / probe / file-producing patterns even when the call also sets
// OutputFile); (zero, false) otherwise so Classify continues.
func classifyCMakeEBuiltin(argv []string) (ClassifyResult, bool) {
	if !(isCMakeDriver(argv[0]) && len(argv) >= 2 && argv[1] == "-E") {
		return ClassifyResult{}, false
	}
	if len(argv) < 3 {
		return ClassifyResult{
			Bucket: BucketRefuse,
			Reason: "cmake -E without an operation",
		}, true
	}
	op := strings.ToLower(argv[2])
	if op == "tar" {
		return classifyCMakeETar(argv)
	}
	if _, ok := supportedCMakeEOps[op]; ok {
		return ClassifyResult{
			Bucket:   BucketCMakeE,
			Reason:   "cmake -E " + op,
			CMakeEOp: op,
		}, true
	}
	return ClassifyResult{
		Bucket: BucketRefuse,
		Reason: "cmake -E " + op + " is not in the v1 supported-op set (supported: " + supportedCMakeEOpsList() + ")",
	}, true
}

// classifyCMakeETar buckets `cmake -E tar <mode> <archive> [files…]` by its
// mode flags (argv[3]). The CREATE form (`c`, e.g. cf / czf / cjf / cJf)
// packages files into an archive — the faithful Bazel shape is pkg_tar, so
// it classifies BucketCMakeE and lifts there. EXTRACT (`x`) produces an
// archive's worth of build-dir files with no argv outputs; it stays
// BucketRefuse so the unspecified-outputs rescue (File-API demand + ninja
// exclusion) recovers them, exactly as before. LIST (`t`) writes only to
// stdout — a console probe with no artifact — so it benign-skips. Anything
// else refuses loudly.
func classifyCMakeETar(argv []string) (ClassifyResult, bool) {
	if len(argv) < 4 {
		return ClassifyResult{Bucket: BucketRefuse, Reason: "cmake -E tar with no mode"}, true
	}
	mode := strings.ToLower(argv[3])
	switch {
	case strings.ContainsAny(mode, "c"):
		return ClassifyResult{Bucket: BucketCMakeE, Reason: "cmake -E tar (create)", CMakeEOp: "tar"}, true
	case strings.ContainsAny(mode, "t"):
		// List-only (tar tf): stdout console listing, no build artifact.
		return ClassifyResult{Bucket: BucketCMakeE, Reason: "cmake -E tar (list — console only)", CMakeEOp: "tar_list"}, true
	default:
		// Extract (tar xf) and unknown modes: refuse so the
		// unspecified-outputs rescue can recover extracted files.
		return ClassifyResult{Bucket: BucketRefuse, Reason: "cmake -E tar " + mode + " (extract/unknown) — outputs recovered via the unspecified-outputs rescue"}, true
	}
}

// classifyRawPosixDriver recognizes raw POSIX filesystem drivers that lift to
// the same shapes as their `cmake -E` analogs (cp/install/touch/ln/mv) or that
// are inert filesystem side-effects with no Bazel output (mkdir/rm/rmdir, and
// chmod/chown/chgrp when nothing is captured). The classifier can't prove a cp
// is build-irrelevant from argv alone (`cp generated.h ${BINARY}/include/` is
// load-bearing), so reproducing the copy as a genrule is SOUND whereas skipping
// it would risk dropping a real compile input. All arms are argv-only here:
// file-vs-directory, symlink-deref, and flag/operand parsing belong in the
// respective lifters (liftCp / liftInstall / liftTouch / liftLn /
// liftRenameLike), which have filesystem access. OUTPUT_VARIABLE /
// RESULT_VARIABLE-bearing copy calls still classify as copy — the copy happens
// regardless; any captured exit/var flows through the dump-vars rescue.
//
// Returns (result, true) when driver matches; (zero, false) otherwise.
func classifyRawPosixDriver(driver string, call shadow.ExecuteProcessCall) (ClassifyResult, bool) {
	switch {
	case consoleOnlyDrivers[driver] && !executeProcessCapturesOutput(call):
		// echo/cat/<algo>sum with NO channel at all — no OUTPUT_/
		// ERROR_FILE, nothing captured (dead captures were cleared
		// before classification; anything still set is live):
		// configure-time console noise. Benign skip. An
		// OUTPUT_FILE-bearing form falls through to FileProducing
		// (the hoist redirects stdout); any live capture rides the
		// dump-vars rescue / refusal paths unchanged.
		return ClassifyResult{Bucket: BucketCMakeE, Reason: driver + " (console output only — no consumable channel)", CMakeEOp: "console_noop"}, true
	case copyDrivers[driver]:
		return ClassifyResult{Bucket: BucketCMakeE, Reason: "cp (POSIX copy)", CMakeEOp: "cp"}, true
	case driver == "install":
		// Issue #376: a copy-with-attributes (and, with -d, a directory
		// create). liftInstall reproduces the copy when the destination is
		// under the build tree, skips benignly for install-prefix staging
		// paths, and treats -d as a no-op.
		return ClassifyResult{Bucket: BucketCMakeE, Reason: "install (POSIX install — copy-with-attributes / -d dir-create)", CMakeEOp: "install"}, true
	case touchDrivers[driver]:
		// POSIX analog of `cmake -E touch`: a configure-time marker-file write
		// recovers to the same empty-file genrule rather than refusing.
		return ClassifyResult{Bucket: BucketCMakeE, Reason: "touch (POSIX file touch)", CMakeEOp: "touch_raw"}, true
	case symlinkDrivers[driver]:
		// POSIX analog of `cmake -E create_symlink` (lifted as a copy):
		// reproducing the link as a copy of the target's bytes at the link
		// path is sound under Bazel's hermetic action model.
		return ClassifyResult{Bucket: BucketCMakeE, Reason: "ln (POSIX link)", CMakeEOp: "ln"}, true
	case renameDrivers[driver]:
		// POSIX analog of `cmake -E rename` (lifted as a copy).
		return ClassifyResult{Bucket: BucketCMakeE, Reason: "mv (POSIX rename)", CMakeEOp: "mv"}, true
	case noopDrivers[driver]:
		// mkdir / rm / rmdir: filesystem side-effects with no consumable Bazel
		// output — the raw analogs of the no-op cmake -E ops. Classify as
		// cmake-e so the lifter skips them benignly rather than dropping the
		// element into the round-2 fallback over a side-effect that can't lose
		// a real compile input.
		return ClassifyResult{Bucket: BucketCMakeE, Reason: driver + " (POSIX filesystem side-effect with no Bazel output)", CMakeEOp: driver}, true
	case benignNoOutputDrivers[driver] && !executeProcessCapturesOutput(call):
		// chmod / chown / chgrp with NO captured output: a pure configure-time
		// filesystem metadata side-effect that produces no Bazel artifact and
		// feeds no value into the graph. Skip benignly rather than refusing
		// (which would drop every other target in the package into the round-2
		// fallback over an inert call — issue #376). STRICT: only when EVERY
		// output channel is absent (executeProcessCapturesOutput covers all
		// writeback variables + stdio redirects). A call that captures a
		// writeback variable or sets OUTPUT_FILE falls through to the normal
		// classifier below, never silently dropped by this benign skip.
		return ClassifyResult{Bucket: BucketCMakeE, Reason: driver + " (configure-time filesystem side-effect, no captured output)", CMakeEOp: driver}, true
	}
	return ClassifyResult{}, false
}

func Classify(call shadow.ExecuteProcessCall) ClassifyResult {
	if len(call.Commands) == 0 {
		return ClassifyResult{
			Bucket: BucketRefuse,
			Reason: "no COMMAND clause",
		}
	}

	argv := call.Commands[0]
	if len(argv) == 0 {
		return ClassifyResult{
			Bucket: BucketRefuse,
			Reason: "empty COMMAND argv",
		}
	}

	driver := executeProcessDriverBasename(argv[0])

	// Multi-COMMAND pipeline: a pipeline whose FIRST stage is a
	// non-hermetic stamp or a host/toolchain probe driver is still a
	// stamp/probe — the downstream stages only post-process stage 0's
	// output (`c++ --version | head`, `git describe | sed`,
	// `uname -m | tr A-Z a-z`); they don't make the call reproducible as
	// a genrule, but they don't change that stage 0 is non-hermetic and
	// emits no build artifact. Classify by stage 0 so the probe
	// no-OUTPUT_FILE skip / stamp handling applies (clears the
	// multi-COMMAND-probe refusal that, e.g., eigen hits). Any other
	// pipeline still refuses — we can't reproduce arbitrary stdout
	// chaining as a Bazel rule, and a non-probe/stamp pipeline may
	// produce a real artifact we'd otherwise silently drop.
	if len(call.Commands) > 1 {
		// Peel a bare shell wrapper off stage 0 so `env GIT_DIR=… git describe |
		// head` classifies by its REAL driver (git), not `env`, and pass the PEELED
		// argv so classifyMultiCommandPipeline's executeProcessRunsHostDetectionScript
		// check also sees through the wrapper (`env sh config.guess | head` is the
		// config.guess probe). The same peel the single-command path uses.
		pArgv := stripWrapperPrefix(argv)
		if len(pArgv) == 0 {
			pArgv = argv
		}
		return classifyMultiCommandPipeline(call, executeProcessDriverBasename(pArgv[0]), pArgv)
	}

	// cmake -E builtin recognition first — overrides stamp /
	// probe / file-producing patterns even if the call also
	// happens to set OutputFile.
	if isMessage(argv, call) {
		return ClassifyResult{Bucket: BucketCMakeE, Reason: "cmake -E " + argv[2] + " prints a message", CMakeEOp: "console_noop"}
	}
	if res, ok := classifyCMakeEBuiltin(argv); ok {
		return res
	}

	// Raw POSIX filesystem drivers (cp / install / touch / ln / mv, the
	// no-op mkdir/rm/rmdir set, and chmod/chown/chgrp with nothing
	// captured) lift to the same shapes as their `cmake -E` analogs or
	// skip benignly.
	if res, ok := classifyRawPosixDriver(driver, call); ok {
		return res
	}

	// Nested cmake configure / build / install (the
	// superbuild-at-configure idiom). Recognized before the
	// stamp/probe driver gates so the RESULT_VARIABLE error-check
	// shape doesn't fall into the unrecognized-probe refusal.
	if res, ok := classifyNestedCMake(driver, call); ok {
		return res
	}

	// Stamp / strong-probe drivers: classification is
	// driver-first regardless of how the call captures
	// output. These tools have no legitimate code-generation
	// use; hoisting them to a build-time genrule would
	// re-introduce the non-hermeticity the refusal is meant to
	// prevent. Diagnostic context (OutputVariable / OutputFile)
	// threads into the reason so operators see the full
	// shape; classification doesn't pivot on it.
	// git repo-LOCATION queries (`git rev-parse --git-dir`,
	// `--show-toplevel`, `--is-inside-work-tree`, …) are NOT value stamps:
	// their output is a path/boolean about where the repo lives, used at
	// configure time (LLVM's find_first_existing_vc_file uses
	// `rev-parse --git-dir` to locate .git and set a reconfigure
	// dependency), never a revision baked into a build artifact. Classify
	// them as a benign probe so they SKIP — a genuine value stamp
	// (`git rev-parse HEAD`, `git describe`) carries a revision operand and
	// stays BucketStamp below (refuse-unless-consumed). Checked before the
	// stamp-driver gate so the location form doesn't get the value-stamp
	// treatment.
	// Peel leading shell wrappers (env / taskset / …) for the stamp/probe
	// recognition cluster so a wrapped `env GIT_DIR=… git rev-parse` /
	// `taskset 0x1 date` classifies by its REAL driver — symmetric with the
	// codegen recognizer's wrapper see-through. realArgv carries the peeled
	// argv so the git-location-query check inspects the git args, not the
	// wrapper's env assignments. An unwrapped call is a no-op (realArgv==argv).
	realArgv := stripWrapperPrefix(argv)
	if len(realArgv) == 0 {
		realArgv = argv
	}
	realDriver := executeProcessDriverBasename(realArgv[0])
	if realDriver == "git" && gitRepoLocationQuery(realArgv) {
		return ClassifyResult{
			Bucket: BucketProbe,
			Reason: "git repo-location query (" + strings.Join(realArgv[1:], " ") + ") — configure-time repo layout, no baked value" + outputContext(call),
		}
	}
	if stampDrivers[realDriver] {
		return ClassifyResult{
			Bucket: BucketStamp,
			Reason: realDriver + " is a stamp / non-hermetic driver" + outputContext(call),
		}
	}
	if strongProbeDrivers[realDriver] {
		return ClassifyResult{
			Bucket: BucketProbe,
			Reason: realDriver + " is a host probe driver" + outputContext(call),
		}
	}
	// Host-triple detection scripts (GNU config.guess / config.sub),
	// usually run as `sh .../config.guess`. The driver is the shell, so
	// the driver-name gates above miss them; recognize the script. Its
	// stdout is the host triple — a configure-time probe with no build
	// artifact, so it classifies as Probe and the no-OUTPUT_FILE rescue
	// skips it (the triple's consequence — generated config headers — is
	// recovered independently).
	if executeProcessRunsHostDetectionScript(argv) {
		return ClassifyResult{
			Bucket: BucketProbe,
			Reason: "host-triple detection script (config.guess/config.sub)" + outputContext(call),
		}
	}
	// Dual-use probe drivers: classify as Probe only when the
	// call shape unambiguously matches the probe pattern
	// (OUTPUT_VARIABLE or RESULT_VARIABLE writeback, without
	// OUTPUT_FILE). Calls with OUTPUT_FILE fall through to the
	// FileProducing case below — `python3 gen.py spec.txt
	// OUTPUT_FILE generated.h` is code generation, not a probe.
	//
	// RESULT_VARIABLE-only shape is the canonical "does this
	// thing exist?" probe (e.g. `execute_process(COMMAND python3
	// -c "import pygments" RESULT_VARIABLE _r OUTPUT_QUIET
	// ERROR_QUIET)` — exit status is the answer). Without
	// RESULT_VARIABLE in the gate, those fall through to Unknown
	// and refuse Tier-1 unnecessarily.
	if dualUseProbeDrivers[driver] && call.OutputFile == "" &&
		(call.OutputVariable != "" || call.ResultVariable != "") {
		channel := "OUTPUT_VARIABLE"
		if call.OutputVariable == "" {
			channel = "RESULT_VARIABLE"
		}
		return ClassifyResult{
			Bucket: BucketProbe,
			Reason: driver + " writing " + channel + " looks like a host/toolchain probe",
		}
	}

	if res, ok := classifyQueryOfTool(realDriver, realArgv, call); ok {
		return res
	}

	// File-producing fallback. OUTPUT_FILE is the strong
	// signal; without it we have no idea what the call did and
	// can't lift it.
	if call.OutputFile != "" {
		return ClassifyResult{
			Bucket: BucketFileProducing,
			Reason: "OUTPUT_FILE declared (" + call.OutputFile + ")",
		}
	}

	// Fall-through: no recognized driver, no cmake -E builtin,
	// no OUTPUT_FILE. Phase 4 collapsed the historical
	// "no recognized lift pattern" catch-all into per-shape
	// diagnoses so the refusal reason names the structural
	// feature missing from the call — what operators need to
	// either change in the CMakeLists.txt to make the call
	// liftable, or what tells them the call genuinely can't
	// be expressed as a Bazel rule.
	return ClassifyResult{
		Bucket: BucketRefuse,
		Reason: unliftableShapeReason(driver, call),
	}
}

// classifyQueryOfTool recognizes calls that only tell something about a tool,
// whichever tool it is.
func classifyQueryOfTool(driver string, argv []string, call shadow.ExecuteProcessCall) (ClassifyResult, bool) {
	if call.OutputFile != "" {
		return ClassifyResult{}, false
	}
	// find_program() yields this if there is no such program. Running it
	// fails, so it has no effect.
	if strings.HasSuffix(argv[0], "-NOTFOUND") {
		return ClassifyResult{Bucket: BucketProbe, Reason: argv[0] + " is a tool that does not exist" + outputContext(call)}, true
	}
	// Such as SDL asking wayland-scanner, or x265 asking nasm. The answer is
	// used at configure time.
	if len(argv) == 2 && slices.Contains([]string{"--version", "-version", "-V", "-v", "--help"}, argv[1]) {
		return ClassifyResult{Bucket: BucketProbe, Reason: driver + " " + argv[1] + " is a query of the tool's version or options" + outputContext(call)}, true
	}
	return ClassifyResult{}, false
}

// unliftableShapeReason builds a structural diagnosis for a
// call that fell through every classifier arm: argv[0] isn't a
// cmake -E builtin, isn't in any stamp/probe driver set, and the
// call doesn't carry an OUTPUT_FILE redirect. The reason names
// exactly which lift signal is missing — operators see the
// structural feature they'd need to add (an OUTPUT_FILE redirect
// to hoist to a build-time genrule, an OUTPUT_VARIABLE to route
// through dump-vars, etc.) rather than a black-box "no
// recognized lift pattern" string.
//
// Driver is the canonical lower-case basename from
// executeProcessDriverBasename; empty when argv[0] itself was
// empty (defensive — Classify rejects len(argv)==0 above so this
// shouldn't fire, but the helper stays defined for it).
func unliftableShapeReason(driver string, call shadow.ExecuteProcessCall) string {
	// Build up the diagnosis from the call shape. The variants
	// distinguished:
	//   - Driver was empty (argv[0] was ""). Already screened above
	//     but threaded into the message defensively.
	//   - OutputVariable / ResultVariable / ResultsVariable /
	//     ErrorVariable: the call writes back to cmake-side state
	//     but isn't a recognized probe/stamp shape. The dump-vars
	//     path can sometimes rescue this (Phase 4); the refusal
	//     reason names the variable for operator triage.
	//   - InputFile: stdin redirect set but no output side — likely
	//     a configure-time consumer with no liftable byproducts.
	//   - Anything else: an opaque side-effect call (creates files
	//     ninja doesn't track, prints to stdout that the call
	//     discards, etc.). The most common shape under this arm.
	if driver == "" {
		return "argv[0] empty after normalisation; no driver to classify"
	}
	suffix := outputContext(call)
	switch {
	case call.OutputVariable != "":
		return driver + " writes OUTPUT_VARIABLE " + call.OutputVariable +
			" but isn't a recognized stamp/probe driver; lift requires either an OUTPUT_FILE redirect (for build-time hoist) or a dump-vars capture of the value"
	case call.ResultsVariable != "":
		return driver + " writes RESULTS_VARIABLE " + call.ResultsVariable +
			" (per-COMMAND exit codes); pipeline status capture has no Bazel analog"
	case call.ResultVariable != "":
		return driver + " writes RESULT_VARIABLE " + call.ResultVariable +
			" but isn't a recognized probe driver (exit-status-as-answer shape only covers known toolchain probes)"
	case call.ErrorVariable != "":
		return driver + " captures stderr into ERROR_VARIABLE " + call.ErrorVariable +
			" with no output channel; configure-time-only diagnostic with no build-time analog"
	case call.InputFile != "":
		return driver + " reads INPUT_FILE " + call.InputFile +
			" with no captured output channel; configure-time side-effect with no liftable signature"
	default:
		return driver + " has no captured output channel (no OUTPUT_FILE, no OUTPUT_VARIABLE, no RESULT_VARIABLE); opaque side-effect call cannot be lifted to a Bazel rule" + suffix
	}
}

// outputContext renders the call's writeback channels
// (OutputVariable, OutputFile) as a leading-space suffix for
// classifier reason messages — e.g. ` writing OUTPUT_VARIABLE
// GIT_SHA`, concatenated onto the bucket label so the final
// reason reads `git is a stamp / non-hermetic driver writing
// OUTPUT_VARIABLE GIT_SHA`. Empty when neither channel is set.
// Threads diagnostic context into stamp / strong-probe refusal
// reasons without re-implementing the formatting at each call
// site.
func outputContext(call shadow.ExecuteProcessCall) string {
	switch {
	case call.OutputVariable != "" && call.OutputFile != "":
		return " writing OUTPUT_VARIABLE " + call.OutputVariable + " with OUTPUT_FILE " + call.OutputFile
	case call.OutputVariable != "":
		return " writing OUTPUT_VARIABLE " + call.OutputVariable
	case call.OutputFile != "":
		return " with OUTPUT_FILE " + call.OutputFile
	}
	return ""
}

// isCMakeDriver reports whether argv[0] names cmake itself —
// the literal string "cmake", a path ending in /cmake, or the
// trace-recorded ${CMAKE_COMMAND} marker that occasionally
// survives variable expansion verbatim.
func isCMakeDriver(arg0 string) bool {
	if arg0 == "${CMAKE_COMMAND}" || arg0 == "$(CMAKE_COMMAND)" {
		return true
	}
	base := executeProcessDriverBasename(arg0)
	return base == "cmake"
}

// isCodegenCandidateBucket reports whether a Classify bucket is one the codegen
// recovery (recognizer + File-API-corroborated unspecified-output lift) may
// claim. BucketRefuse is the canonical "we don't know" case; Probe and Stamp
// are included so a dual-use generator with a side capture — bucketed by the
// driver-name gate before its file outputs are considered — can still be
// recovered. The lifts self-gate on real evidence, so a pure probe declines.
func isCodegenCandidateBucket(b Bucket) bool {
	return b == BucketRefuse || b == BucketProbe || b == BucketStamp
}

// interpreterDrivers names argv[0] basenames that are script INTERPRETERS,
// not the generator themselves — `python gen.py …`, `perl xxd.pl …`. For
// codegen recognition the meaningful "driver" is the SCRIPT (the first non-flag
// token after the interpreter), not the interpreter, so a recognizer / tool-
// convention keyed on the script name can match. Kept separate from
// dualUseProbeDrivers (which includes compilers) — only true scripting
// interpreters peel.
var interpreterDrivers = map[string]bool{
	"python":  true,
	"python3": true,
	"python2": true,
	"perl":    true,
	"ruby":    true,
	"node":    true,
}

// codegenRecognitionDriver returns the (driver, args) a codegen recognizer
// should key on for an execute_process argv. Normally that's the argv[0]
// basename and the remaining args. When argv[0] is a script interpreter
// (python/perl/…), it peels the interpreter so the SCRIPT becomes the driver:
// `python codegen.py --foo bar` is recognized by `codegen.py` with args
// `--foo bar`. Interpreter flags before the script (`python -B gen.py`) are
// skipped; an inline-code / stdin invocation (`python -c …`, `perl -e …`,
// `node -e …`, `… -`) has no script to recognize and returns ("", nil). A
// non-interpreter argv[0] is returned verbatim, so protoc-style tools are
// unaffected.
func codegenRecognitionDriver(argv []string) (string, []string) {
	if len(argv) == 0 {
		return "", nil
	}
	d0 := executeProcessDriverBasename(argv[0])
	if !interpreterDrivers[d0] {
		return d0, argv[1:]
	}
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		switch {
		case a == "-c" || a == "-e" || a == "--eval" || a == "-":
			return "", nil // inline code / stdin — no script file to key on
		case strings.HasPrefix(a, "-"):
			continue // interpreter flag (python -B, perl -w)
		default:
			return executeProcessDriverBasename(a), argv[i+1:]
		}
	}
	return "", nil
}

// executeProcessDriverBasename returns the canonical basename
// of an argv[0] for driver-pattern matching, normalised so
// the stamp / probe / cmake-driver maps don't have to carry
// per-platform variants:
//
//   - Strips any path component (`/usr/bin/cmake` →
//     `cmake`, `C:\Program Files\CMake\bin\cmake.exe` →
//     `cmake.exe`).
//   - Strips a trailing `.exe` (case-insensitive) so
//     Windows-style absolute paths classify the same as
//     POSIX bare names.
//   - Lowercases the result so case-insensitive filesystems
//     (Windows, macOS HFS+) classify identically to the
//     canonical lower-case driver-map keys.
//   - Strips the version of a dual-use driver (`python3.12` →
//     `python3`, `gcc-13` → `gcc`). FindPython3 and friends
//     resolve links, so this is the spelling that a call through
//     ${Python3_EXECUTABLE} has on most distributions.
//
// Pure string ops; no filesystem access.
func executeProcessDriverBasename(arg0 string) string {
	if arg0 == "" {
		return ""
	}
	// Handle Windows-style backslash separators in addition
	// to POSIX forward slashes. filepath.Base on a host
	// where filepath.Separator is '/' won't strip
	// `C:\foo\bar` — handle the cross-platform shape
	// explicitly.
	base := arg0
	if i := strings.LastIndexAny(base, `/\`); i >= 0 {
		base = base[i+1:]
	}
	if strings.HasSuffix(strings.ToLower(base), ".exe") {
		base = base[:len(base)-len(".exe")]
	}
	base = strings.ToLower(base)
	if unversioned := driverVersionSuffix.ReplaceAllString(base, ""); dualUseProbeDrivers[unversioned] {
		return unversioned
	}
	return base
}

// driverVersionSuffix matches the version in the name of a tool, except
// for a major version that directly follows the name: "python3" is a
// name of its own.
var driverVersionSuffix = regexp.MustCompile(`(-[0-9]+)?(\.[0-9]+)*$`)

// realExecuteProcessDriver returns the canonical driver basename of an argv
// after peeling leading shell wrappers (env / sh / bash / taskset / nice /
// ionice and their K=V / flag args — stripWrapperPrefix), so a wrapped stamp
// like `env GIT_DIR=… git rev-parse HEAD` or `taskset 0x1 date` classifies (and
// keys) by its REAL driver (git / date), not the wrapper. This mirrors the
// codegen recognizer, which sees through the same wrappers via
// stripWrapperPrefix in codegenCommandFromArgv. `cmake -E env/chdir` is peeled
// upstream by normalizeCMakeECall before classification; this covers the bare
// (non-cmake) wrappers that normalization doesn't. `sh -c "<script>"` keeps the
// shell as the driver (stripWrapperPrefix's -c guard) — its quoted command
// isn't a clean argv to classify, so it stays unrecognized as before.
func realExecuteProcessDriver(argv []string) string {
	if len(argv) == 0 {
		return ""
	}
	if peeled := stripWrapperPrefix(argv); len(peeled) > 0 {
		return executeProcessDriverBasename(peeled[0])
	}
	return executeProcessDriverBasename(argv[0])
}
