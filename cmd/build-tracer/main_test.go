package main_test

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// nativeBackendCompiledIn mirrors cmd/build-tracer's
// nativeBackendAvailable() — the only platform with the native
// ptrace backend compiled in is linux/amd64 (per the build
// constraints on native_linux_amd64.go vs. native_other.go).
// Tests that exercise the native path skip when this is false;
// they no longer use `strace`-on-PATH as a proxy for "this host
// can ptrace" because that conflates two unrelated concerns
// (the strace fallback vs. the native backend).
func nativeBackendCompiledIn() bool {
	return runtime.GOOS == "linux" && runtime.GOARCH == "amd64"
}

// TestBuildTracer_E2E confirms build-tracer wraps a command
// under strace and produces a trace artifact containing the
// expected execve line. Skipped if strace isn't available
// on PATH (CI containers without ptrace permission would
// trip the run; this test gates on the host being capable).
func TestBuildTracer_E2E(t *testing.T) {
	if _, err := exec.LookPath("strace"); err != nil {
		t.Skip("strace not on PATH; skipping")
	}

	tmp := t.TempDir()
	bin := filepath.Join(tmp, "build-tracer")
	out := filepath.Join(tmp, "trace.log")

	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = mustDir(t)
	if err := build.Run(); err != nil {
		t.Fatalf("go build: %v", err)
	}

	// Run a trivial command under the tracer; assert the
	// trace records its execve. /bin/true picks because it
	// has minimal subprocess noise.
	cmd := exec.Command(bin, "--out="+out, "--", "/bin/true")
	if err := cmd.Run(); err != nil {
		t.Fatalf("build-tracer run: %v", err)
	}
	body, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read trace: %v", err)
	}
	if !strings.Contains(string(body), "execve(\"/bin/true\"") {
		t.Errorf("trace missing /bin/true execve\n--body--\n%s", body)
	}
}

// TestBuildTracer_NativeCapturesForkedExecve is a stronger
// check than _E2E: it runs `sh -c '/bin/true'` so the cmd
// path forks (sh) before exec'ing the leaf (/bin/true). The
// native backend has to follow the fork via
// PTRACE_O_TRACEFORK/CLONE and capture the leaf's execve.
// Skipped on non-amd64 Linux where the native backend isn't
// compiled in.
func TestBuildTracer_NativeCapturesForkedExecve(t *testing.T) {
	if !nativeBackendCompiledIn() {
		t.Skip("native backend not compiled in for this GOOS/GOARCH")
	}
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "build-tracer")
	out := filepath.Join(tmp, "trace.log")

	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = mustDir(t)
	if err := build.Run(); err != nil {
		t.Fatalf("go build: %v", err)
	}

	cmd := exec.Command(bin, "--out="+out, "--", "/bin/sh", "-c", "/bin/true")
	if err := cmd.Run(); err != nil {
		t.Fatalf("build-tracer run: %v", err)
	}
	body, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	// Both the wrapping shell AND the forked leaf should
	// appear. The leaf's execve is what proves fork-following
	// works (we synthesize the wrapping shell's exec from
	// cmd.Args at startup; the leaf can only come from a
	// PTRACE_EVENT_FORK + child syscall stop).
	for _, want := range []string{"execve(\"/bin/sh\"", "execve(\"/bin/true\""} {
		if !strings.Contains(string(body), want) {
			t.Errorf("native trace missing %q\n--body--\n%s", want, body)
		}
	}
}

// TestBuildTracer_StraceFallback confirms the strace shim is
// reachable via --strace, so non-amd64 hosts (or ones where
// the native backend has issues) have a working fallback.
func TestBuildTracer_StraceFallback(t *testing.T) {
	if _, err := exec.LookPath("strace"); err != nil {
		t.Skip("strace not on PATH; skipping")
	}
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "build-tracer")
	out := filepath.Join(tmp, "trace.log")

	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = mustDir(t)
	if err := build.Run(); err != nil {
		t.Fatalf("go build: %v", err)
	}
	cmd := exec.Command(bin, "--strace", "--out="+out, "--", "/bin/true")
	if err := cmd.Run(); err != nil {
		t.Fatalf("build-tracer --strace run: %v", err)
	}
	body, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `execve("/bin/true"`) {
		t.Errorf("strace-fallback trace missing /bin/true execve\n--body--\n%s", body)
	}
}

// TestBuildTracer_PropagatesExit confirms a non-zero exit from
// the wrapped command surfaces from build-tracer too. ptrace
// permissions can suppress this on hardened sandboxes; the
// test skips when the strace invocation itself fails for
// non-exit reasons.
func TestBuildTracer_PropagatesExit(t *testing.T) {
	if _, err := exec.LookPath("strace"); err != nil {
		t.Skip("strace not on PATH; skipping")
	}

	tmp := t.TempDir()
	bin := filepath.Join(tmp, "build-tracer")
	out := filepath.Join(tmp, "trace.log")

	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = mustDir(t)
	if err := build.Run(); err != nil {
		t.Fatalf("go build: %v", err)
	}

	cmd := exec.Command(bin, "--out="+out, "--", "/bin/false")
	err := cmd.Run()
	if err == nil {
		t.Fatalf("expected non-zero exit; got nil")
	}
	if ee, ok := err.(*exec.ExitError); ok {
		if ee.ExitCode() == 0 {
			t.Errorf("expected non-zero exit; got 0")
		}
	}
}

// TestBuildTracer_SourceRootCapturesOpenatNative verifies that
// --source-root opts the native backend into capturing openat
// reads, that canonicalize rewrites the path source-relative,
// and that the volatile fd return value gets stripped. End-to-
// end exercise of the trace-side configure-time read oracle.
func TestBuildTracer_SourceRootCapturesOpenatNative(t *testing.T) {
	if !nativeBackendCompiledIn() {
		t.Skip("native backend not compiled in for this GOOS/GOARCH")
	}
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "build-tracer")
	out := filepath.Join(tmp, "trace.log")
	srcRoot := filepath.Join(tmp, "src")
	if err := os.Mkdir(srcRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	probePath := filepath.Join(srcRoot, "probe.txt")
	if err := os.WriteFile(probePath, []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = mustDir(t)
	if err := build.Run(); err != nil {
		t.Fatalf("go build: %v", err)
	}

	// /bin/cat opens the probe file via openat(AT_FDCWD, ...).
	// With --source-root pointing at our tmp src dir, the
	// canonical trace should carry the rewritten path
	// "probe.txt" with the fd suffix replaced by `?`.
	cmd := exec.Command(bin, "--source-root="+srcRoot, "--out="+out, "--", "/bin/cat", probePath)
	cmd.Stdout = nil
	if err := cmd.Run(); err != nil {
		t.Fatalf("build-tracer run: %v", err)
	}
	body, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	got := string(body)
	if !strings.Contains(got, `openat(AT_FDCWD, "probe.txt"`) {
		t.Errorf("trace missing source-relative openat for probe.txt\n--body--\n%s", got)
	}
	if !strings.Contains(got, " = ?") {
		t.Errorf("trace missing fd-stripped suffix `= ?`\n--body--\n%s", got)
	}
	// Out-of-tree opens (libc.so, /etc/passwd, etc.) must not
	// appear — the canonicalize filter drops them.
	if strings.Contains(got, "libc.so") || strings.Contains(got, "/etc/") {
		t.Errorf("trace leaked out-of-tree openat lines\n--body--\n%s", got)
	}
}

// TestBuildTracer_SourceRootCapturesRelativeReads verifies that reads
// of files by a path relative to the working directory are captured,
// like those of headers below -I.. in a build directory.
func TestBuildTracer_SourceRootCapturesRelativeReads(t *testing.T) {
	if !nativeBackendCompiledIn() {
		t.Skip("native backend not compiled in for this GOOS/GOARCH")
	}
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "build-tracer")
	out := filepath.Join(tmp, "trace.log")
	srcRoot := filepath.Join(tmp, "src")
	if err := os.MkdirAll(filepath.Join(srcRoot, "build"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcRoot, "probe.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = mustDir(t)
	if err := build.Run(); err != nil {
		t.Fatalf("go build: %v", err)
	}
	cmd := exec.Command(bin, "--source-root="+srcRoot, "--out="+out, "--", "/bin/cat", "../probe.txt")
	cmd.Dir = filepath.Join(srcRoot, "build")
	if err := cmd.Run(); err != nil {
		t.Fatalf("build-tracer run: %v", err)
	}
	body, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `openat(AT_FDCWD, "probe.txt"`) {
		t.Errorf("trace is missing the read of ../probe.txt\n--body--\n%s", body)
	}
}

// TestBuildTracer_SourceRootCapturesOpenatStrace mirrors the
// native test against the --strace fallback path.
func TestBuildTracer_SourceRootCapturesOpenatStrace(t *testing.T) {
	if _, err := exec.LookPath("strace"); err != nil {
		t.Skip("strace not on PATH; skipping")
	}
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "build-tracer")
	out := filepath.Join(tmp, "trace.log")
	srcRoot := filepath.Join(tmp, "src")
	if err := os.Mkdir(srcRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	probePath := filepath.Join(srcRoot, "probe.txt")
	if err := os.WriteFile(probePath, []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = mustDir(t)
	if err := build.Run(); err != nil {
		t.Fatalf("go build: %v", err)
	}

	cmd := exec.Command(bin, "--strace", "--source-root="+srcRoot, "--out="+out, "--", "/bin/cat", probePath)
	cmd.Stdout = nil
	if err := cmd.Run(); err != nil {
		t.Fatalf("build-tracer --strace run: %v", err)
	}
	body, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	got := string(body)
	if !strings.Contains(got, `openat(AT_FDCWD, "probe.txt"`) {
		t.Errorf("strace-fallback trace missing source-relative openat for probe.txt\n--body--\n%s", got)
	}
	if !strings.Contains(got, " = ?") {
		t.Errorf("strace-fallback trace missing fd-stripped suffix `= ?`\n--body--\n%s", got)
	}
}

// TestBuildTracer_NoSourceRootSkipsOpenat confirms the legacy
// AC byte schema: without --source-root, openat events are
// dropped entirely so existing AC entries (computed against
// execve-only traces) remain valid.
func TestBuildTracer_NoSourceRootSkipsOpenat(t *testing.T) {
	if _, err := exec.LookPath("strace"); err != nil {
		t.Skip("strace not on PATH; skipping")
	}
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "build-tracer")
	out := filepath.Join(tmp, "trace.log")
	probePath := filepath.Join(tmp, "probe.txt")
	if err := os.WriteFile(probePath, []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = mustDir(t)
	if err := build.Run(); err != nil {
		t.Fatalf("go build: %v", err)
	}

	cmd := exec.Command(bin, "--out="+out, "--", "/bin/cat", probePath)
	cmd.Stdout = nil
	if err := cmd.Run(); err != nil {
		t.Fatalf("build-tracer run: %v", err)
	}
	body, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "openat(") {
		t.Errorf("legacy mode leaked openat into trace.log\n--body--\n%s", body)
	}
}

func mustDir(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	return wd
}

func TestBuildTracer_OutReads(t *testing.T) {
	if !nativeBackendCompiledIn() {
		t.Skip("requires the native backend")
	}
	bin := filepath.Join(t.TempDir(), "build-tracer")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = mustDir(t)
	if err := build.Run(); err != nil {
		t.Fatalf("go build: %v", err)
	}
	source, system := t.TempDir(), t.TempDir()
	for _, p := range []string{source + "/in.txt", system + "/out.txt"} {
		if err := os.WriteFile(p, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	trace, reads, generated := filepath.Join(t.TempDir(), "trace"), filepath.Join(t.TempDir(), "reads"), t.TempDir()
	old := time.Now().Add(-time.Hour)
	if err := os.WriteFile(source+"/old.c", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(source+"/old.c", old, old); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "--out", trace, "--out-reads", reads, "--out-generated", generated, "--source-root", source, "--",
		"/bin/sh", "-c", "mkdir sub; echo generated > sub/new.c; cat old.c sub/new.c; rm sub/new.c; cat in.txt "+system+"/out.txt "+system+"/out.txt; cat "+system+"/missing || :")
	cmd.Dir = source
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	body, err := os.ReadFile(reads)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	if err := json.Unmarshal(body, &paths); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(paths, system+"/out.txt") || slices.Contains(paths, system+"/missing") || slices.Contains(paths, source+"/in.txt") {
		t.Errorf("unexpected reads: %q", paths)
	}
	body, err = os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"in.txt"`) || strings.Contains(string(body), `openat(AT_FDCWD, "`+system) {
		t.Errorf("unexpected trace: %s", body)
	}
	if body, err := os.ReadFile(generated + "/sub/new.c"); err != nil || string(body) != "generated\n" {
		t.Errorf("generated source: %q, %v", body, err)
	}
	if _, err := os.Stat(generated + "/old.c"); err == nil {
		t.Error("sources that already existed should not get copied")
	}
}

// TestBuildTracer_ReadsWithoutNotifications checks that it makes no difference
// whether the kernel is able to send notifications of files that get opened.
func TestBuildTracer_ReadsWithoutNotifications(t *testing.T) {
	if !nativeBackendCompiledIn() {
		t.Skip("requires the native backend")
	}
	bin := filepath.Join(t.TempDir(), "build-tracer")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = mustDir(t)
	if err := build.Run(); err != nil {
		t.Fatalf("go build: %v", err)
	}
	source, system := t.TempDir(), t.TempDir()
	for _, p := range []string{source + "/a.h", source + "/b.h", system + "/c.h", system + "/unused.h", system + "/written.h"} {
		if err := os.WriteFile(p, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{"/link.h": system + "/c.h", "/dangling.h": system + "/missing.h"} {
		if err := os.Symlink(target, source+link); err != nil {
			t.Fatal(err)
		}
	}
	script := `
mkdir sub
for i in 1 2 3 4 5 6 7 8; do
  (cd sub; for j in 1 2 3 4 5 6 7 8 9; do cat ../a.h ../missing$j.h $SYSTEM/missing$j.h; done; echo $i > new$i.c; cat new$i.c) &
done
wait
cat b.h link.h dangling.h a.h/file $SYSTEM/c.h $SYSTEM
echo >> $SYSTEM/written.h
exit 3
`
	record := func(environment ...string) (string, []string) {
		if err := os.RemoveAll(source + "/sub"); err != nil {
			t.Fatal(err)
		}
		trace, reads, generated := filepath.Join(t.TempDir(), "trace"), filepath.Join(t.TempDir(), "reads"), t.TempDir()
		cmd := exec.Command(bin, "--out", trace, "--out-reads", reads, "--out-generated", generated, "--source-root", source, "--", "/bin/sh", "-c", script)
		cmd.Dir = source
		cmd.Env = append(append(os.Environ(), "SYSTEM="+system), environment...)
		if out, err := cmd.CombinedOutput(); cmd.ProcessState.ExitCode() != 3 {
			t.Fatalf("%v: %s", err, out)
		}
		copies, err := filepath.Glob(generated + "/sub/new*.c")
		if err != nil || len(copies) != 8 {
			t.Errorf("generated sources: %q, %v", copies, err)
		}
		body, err := os.ReadFile(reads)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := os.ReadFile(trace)
		if err != nil {
			t.Fatal(err)
		}
		// Processes run at the same time.
		return string(body), slices.Sorted(strings.Lines(string(lines)))
	}
	reads, trace := record()
	stopReads, stopTrace := record("BUILD_TRACER_STOP_READS=1")
	if reads != stopReads {
		t.Errorf("reads differ: %s\n%s", reads, stopReads)
	}
	if !slices.Equal(trace, stopTrace) {
		t.Errorf("traces differ: %s\n%s", trace, stopTrace)
	}
	if !strings.Contains(reads, "/c.h") || strings.Contains(reads, "missing") || strings.Contains(reads, "written") {
		t.Errorf("unexpected reads: %s", reads)
	}
}

func TestBuildTracer_CreateBelow(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "build-tracer")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = mustDir(t)
	if err := build.Run(); err != nil {
		t.Fatalf("go build: %v", err)
	}
	source, below := t.TempDir(), t.TempDir()
	program := filepath.Join(t.TempDir(), "create")
	if err := os.WriteFile(program, []byte("#!/bin/sh\necho >> "+source+"/runs\necho \"${1##*/}\" > \"$1\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"BUILD_TRACER_STOP_READS=", "BUILD_TRACER_STOP_READS=1"} {
		cmd := exec.Command(bin, "--out", filepath.Join(t.TempDir(), "trace"), "--source-root", source, "--create-below", below, "--create-with", program, "--",
			"/bin/sh", "-c", `read a < "$1/a"; read b < "$1/a"; read c < "$1/c"; echo $a $b $c; exit 3`, "sh", below)
		cmd.Env = append(os.Environ(), mode)
		out, err := cmd.Output()
		if cmd.ProcessState.ExitCode() != 3 || string(out) != "a a c\n" {
			t.Errorf("%s: %v: %q", mode, err, out)
		}
		if runs, err := os.ReadFile(source + "/runs"); err != nil || len(runs) != 2 {
			t.Errorf("%s: got run %d times", mode, len(runs))
		}
		if err := errors.Join(os.Remove(below+"/a"), os.Remove(below+"/c"), os.Remove(source+"/runs")); err != nil {
			t.Error(err)
		}
	}
}
