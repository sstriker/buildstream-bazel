package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// TestBuildTracer_OutMarked checks which uses of files that lack their contents
// it reports: any, except for making a copy.
func TestBuildTracer_OutMarked(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("requires Linux on amd64")
	}
	bin := filepath.Join(t.TempDir(), "build-tracer")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v: %s", err, out)
	}
	const marker = "Contents of "
	for _, test := range []struct{ name, script, want string }{
		{"existence", "test -s a.h; ls; stat a.h", `[]`},
		{"copy", "cp a.h x; cp x y; mv y z; ln -s a.h l; install -m 644 a.h i", `[]`},
		{"read", "cat a.h", `["a.h"]`},
		{"include", "read line < sub/b.h", `["sub/b.h"]`},
		{"copy that is read", "mkdir d; cp a.h d/x; cd d; cat x", `["a.h"]`},
		{"symlink", "ln -s sub/b.h l; cat l", `["sub/b.h"]`},
		{"symlink out of a directory", "ln -s ../a.h sub/l; cd sub; cat l", `["a.h"]`},
		{"read and write", "exec 5<>a.h", `["a.h"]`},
		{"only write", "echo x > a.h; echo x >> sub/b.h", `[]`},
		{"other system calls", "python3 -c 'import ctypes; l = ctypes.CDLL(None); l.syscall(2, b\"a.h\", 0); h = (ctypes.c_uint64 * 3)(); l.syscall(437, -100, b\"sub/b.h\", h, 24)'", `["a.h","sub/b.h"]`},
		{"path that needs symlinks to be followed first", "ln -s sub/deep/er l; cat l/../../b.h", `["sub/b.h"]`},
		{"ordinary file", "cat plain missing sub", `[]`},
		{"marker elsewhere", "echo; cat later", `[]`},
		{"background", "(sleep 0.2; cat a.h) >/dev/null 2>&1 &", `["a.h"]`},
		{"several processes", "for i in 1 2 3 4 5 6 7 8; do cat a.h sub/b.h plain & done; wait", `["a.h","sub/b.h"]`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			if err := os.MkdirAll(root+"/sub/deep/er", 0o755); err != nil {
				t.Fatal(err)
			}
			for name, content := range map[string]string{
				"a.h":     marker + "a.h\n",
				"sub/b.h": marker + "sub/b.h\n",
				"plain":   "x\n",
				"later":   "x\n" + marker + "x\n",
			} {
				if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			out := filepath.Join(t.TempDir(), "marked.json")
			cmd := exec.Command(bin, "--marker", marker, "--out-marked", out, "--", "/bin/sh", "-c", test.script+"\nexit 3")
			cmd.Dir = root
			if output, _ := cmd.CombinedOutput(); cmd.ProcessState.ExitCode() != 3 {
				t.Fatalf("exit code %d: %s", cmd.ProcessState.ExitCode(), output)
			}
			got, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != test.want+"\n" {
				t.Errorf("got %s, want %s", got, test.want)
			}
		})
	}
	t.Run("usage", func(t *testing.T) {
		for _, args := range [][]string{
			{"--out-marked", "x", "--", "true"},
			{"--marker", "x", "--", "true"},
			{"--marker", "x", "--out-marked", "x", "--out", "y", "--", "true"},
		} {
			cmd := exec.Command(bin, args...)
			if _ = cmd.Run(); cmd.ProcessState.ExitCode() != 2 {
				t.Errorf("%q: exit code %d", args, cmd.ProcessState.ExitCode())
			}
		}
	})
}
