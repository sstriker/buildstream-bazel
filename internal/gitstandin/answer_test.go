package gitstandin

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// checkout is a repository to ask both this and the actual git about.
type checkout struct {
	t    *testing.T
	root string
	// repositories are the descriptions.
	repositories map[string]*Repository
}

func environment() []string {
	return []string{
		"PATH=" + os.Getenv("PATH"), "HOME=/nonexistent", "LC_ALL=C", "TZ=UTC", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Jane Doe", "GIT_AUTHOR_EMAIL=jane@example.com", "GIT_AUTHOR_DATE=2025-02-03T04:05:06+0530",
		"GIT_COMMITTER_NAME=John Doe", "GIT_COMMITTER_EMAIL=john@example.com", "GIT_COMMITTER_DATE=2025-03-04T05:06:07-0330",
	}
}

func (c *checkout) git(directory, input string, arguments ...string) (string, int) {
	c.t.Helper()
	command := exec.Command("git", arguments...)
	command.Dir = filepath.Join(c.root, directory)
	command.Env = environment()
	command.Stdin = strings.NewReader(input)
	var output bytes.Buffer
	command.Stdout = &output
	var failed *exec.ExitError
	if err := command.Run(); err != nil && !errors.As(err, &failed) {
		c.t.Fatal(err)
	}
	return output.String(), command.ProcessState.ExitCode()
}

func (c *checkout) setUp(commands ...string) {
	c.t.Helper()
	for _, command := range commands {
		if _, code := c.git("", "", strings.Split(command, " ")...); code != 0 {
			c.t.Fatalf("git %s failed", command)
		}
	}
}

func (c *checkout) write(files map[string]string) {
	c.t.Helper()
	for name, content := range files {
		path := filepath.Join(c.root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			c.t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			c.t.Fatal(err)
		}
	}
}

func (c *checkout) ask(directory, input string, arguments ...string) (Answer, error) {
	question := &Question{
		Arguments: arguments, Directory: filepath.Join(c.root, directory), Environment: func(string) string { return "" },
		Input: strings.NewReader(input), Repositories: c.repositories,
	}
	return question.Ask()
}

func (c *checkout) describe() {
	c.t.Helper()
	repository, err := Describe(c.root)
	if err != nil {
		c.t.Fatal(err)
	}
	c.repositories = map[string]*Repository{c.root: repository}
}

// newCheckout creates a repository with two commits, and a tag of the first one.
func newCheckout(t *testing.T) *checkout {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("there is no git")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &checkout{t: t, root: root}
	c.write(map[string]string{
		".gitattributes": "/tests export-ignore\n*.txt text\n",
		".gitmodules":    "[submodule \"lib\"]\n\tpath = lib\n\turl = https://example.com/lib\n",
		"src/a.c":        "a", "src/deep/b.c": "b", "tests/c.txt": "c", "with space": "d",
	})
	c.setUp("init -q -b main", "config core.abbrev auto", "add -A", "commit -q -m First", "tag v1.0", "tag -a -m Release release-1.0")
	c.write(map[string]string{"src/a.c": "changed"})
	c.setUp("add -A")
	if _, code := c.git("", "Second line\nof the subject\n\nBody\n\nMore\n", "commit", "-q", "-F", "-"); code != 0 {
		t.Fatal("git commit failed")
	}
	c.setUp("checkout -q --detach")
	c.describe()
	return c
}

// compare tells if this has the same answers as the actual git, by directory.
func (c *checkout) compare(directory string, questions ...string) {
	c.t.Helper()
	for _, question := range questions {
		arguments := strings.Split(question, " ")
		answer, err := c.ask(directory, "", arguments...)
		if err != nil {
			c.t.Errorf("git %s: %v", question, err)
			continue
		}
		if output, code := c.git(directory, "", arguments...); output != answer.Output || code != answer.Code {
			c.t.Errorf("git %s: got %d %q, want %d %q", question, answer.Code, answer.Output, code, output)
		}
	}
}

func TestAnswersAreThoseOfGit(t *testing.T) {
	c := newCheckout(t)
	head, _ := c.git("", "", "rev-parse", "HEAD")
	head = strings.TrimSpace(head)
	c.compare("",
		"describe", "describe --tags", "describe --long", "describe --abbrev=0", "describe --abbrev=4 HEAD", "describe --abbrev=40 --dirty",
		"describe --tags --match v*", "describe --tags --match v[[:digit:]]*", "describe --match v*", "describe --always --match none",
		"describe --tags --exclude release* --long", "describe --exact-match", "describe --exact-match v1.0 --tags", "describe release-1.0",
		"log -1 --format=%H", "log -1 --pretty=format:%h", "log --format=%s|%b|%B|%t|%T|%P", "log -n1 --format=%an,%ae,%al,%cn,%ce",
		"log -1 --format=%ad|%aD|%ai|%aI|%as|%at", "log -1 --format=%cd|%cD|%ci|%cI|%cs|%ct", "log --oneline", "log --format=oneline",
		"log -1 --format=%ad --date=short", "log -1 --format=%ad --date=iso", "log -1 --format=%ad --date=unix", "log -1 --format=%ad --date=raw",
		"log -1 --format=%ad --date=format:%Y%m%d.%H%M%S.%j.%b", "log -1 --format=%cd --date=format-local:%Y%m%d%H%M.%S",
		"log -1 --format=%cd --date=iso-local", "log --format=%x41%%%n%H v1.0", "log --pretty=format:%h v1.0..HEAD", "log -1 --format=%D release-1.0",
		"show -s --format=%ci HEAD", "show -s --format=%H v1.0",
		"rev-list HEAD", "rev-list --count HEAD", "rev-list v1.0..HEAD", "rev-list --max-count=1 HEAD", "rev-list HEAD ^v1.0", "rev-list v1.0.. --count --first-parent",
		"rev-parse HEAD", "rev-parse --short HEAD", "rev-parse --short=12 HEAD", "rev-parse v1.0 release-1.0", "rev-parse release-1.0^{}",
		"rev-parse --verify HEAD", "rev-parse --verify none", "rev-parse -q --verify none", "rev-parse none", "rev-parse --abbrev-ref HEAD",
		"rev-parse refs/tags/v1.0", "rev-parse "+head[:10], "rev-parse --is-shallow-repository",
		"status --porcelain", "status -s", "diff --quiet", "diff-index --name-only HEAD", "diff-index --quiet HEAD --", "update-index -q --refresh",
		"ls-files", "ls-files -s", "ls-files -z src", "ls-files *.c", "ls-files -- . :(exclude,attr:text)", "ls-files --error-unmatch none",
		"ls-files :!src", "ls-tree -r HEAD", "ls-tree -r --name-only HEAD",
		"check-attr text tests/c.txt src/a.c", "check-attr -z export-ignore -- tests/c.txt", "check-attr -a tests/c.txt",
		"tag", "tag -l v*", "tag --points-at HEAD", "tag --points-at v1.0", "rm -n src/a.c", "rm -n none", "rm -n -r src",
		"config --get user.name", "config core.bare", "config --file .gitmodules submodule.lib.path", "config --file .gitmodules submodule.lib.none",
		"cat-file blob HEAD:src/a.c", "cat-file blob "+head+":src/none", "branch --show-current", "symbolic-ref -q HEAD", "symbolic-ref HEAD", "remote -v",
		"rev-parse --git-dir --show-toplevel --show-prefix --show-cdup --is-inside-work-tree --is-inside-git-dir",
		"--git-dir=.git describe --tags", "-c log.showSignature=false log -1 --format=%h")
	c.compare("src/deep",
		"rev-parse --git-dir --show-toplevel --show-prefix --show-cdup", "ls-files", "ls-files -s", "-C .. ls-files", "check-attr text b.c",
		"rm -n b.c", "describe --tags")
	for _, input := range []string{"tests/c.txt\x00src/a.c\x00tests/\x00src/\x00src/deep/\x00", ""} {
		arguments := []string{"check-attr", "-z", "--stdin", "export-ignore"}
		want, _ := c.git("", input, arguments...)
		if got, err := c.ask("", input, arguments...); err != nil || got.Output != want {
			t.Errorf("git check-attr: got %q %v, want %q", got.Output, err, want)
		}
	}
}

func TestShallowRepository(t *testing.T) {
	origin := newCheckout(t)
	c := &checkout{t: t, root: filepath.Join(t.TempDir(), "clone")}
	origin.setUp("clone -q --depth 1 --branch v1.0 file://" + origin.root + " " + c.root)
	c.root, _ = filepath.EvalSymlinks(c.root)
	c.describe()
	c.compare("",
		"rev-parse --is-shallow-repository", "describe --tags", "log --format=%h|%P|%s", "log -1 --format=%cs -- src/a.c", "log -1 --format=%cs -- none",
		"log -1 --pretty=format:x .", "rev-list v1.0..HEAD")
	c.compare("src", "log -1 --format=%cs a.c", "log -1 --format=%cs -- ../tests")
}

func TestUnanswered(t *testing.T) {
	c := newCheckout(t)
	for _, question := range []string{
		"log", "log --stat --format=%h", "log -1 --format=%G?", "log --format=%h -- src/a.c", "show HEAD", "describe --contains v1.0", "describe --all",
		"rev-parse HEAD^", "rev-parse HEAD^{tree}", "rev-parse abcdef12", "commit -m x", "add src", "init", "apply x.patch", "ls-files -o",
		"diff v1.0", "diff v1.0 HEAD", "tag new", "config user.name me", "rm src/a.c", "status --porcelain=v2", "cat-file blob v1.0:src/a.c",
		"check-attr text none", "log -1 --format=%ar", "log -1 --format=%ad --date=relative", "--exec-path", "",
	} {
		var unanswered *Unanswered
		if answer, err := c.ask("", "", strings.Split(question, " ")...); !errors.As(err, &unanswered) {
			t.Errorf("git %s: got %+v %v", question, answer, err)
		}
	}
	c.write(map[string]string{"src/a.c": "changed by a build"})
	if answer, err := c.ask("", "", "cat-file", "blob", "HEAD:src/a.c"); err == nil {
		t.Errorf("got %+v for a file that changed", answer)
	}
}

func TestWithoutDescription(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &checkout{t: t, root: root}
	if answer, err := c.ask("", "", "rev-parse", "HEAD"); err != nil || answer.Code != 128 {
		t.Errorf("got %+v %v without a repository", answer, err)
	}
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	for question, want := range map[string]string{
		"--version": "git version " + Version + "\n", "rev-parse --git-dir": ".git\n", "diff --quiet": "", "status --porcelain": "",
	} {
		if answer, err := c.ask("", "", strings.Split(question, " ")...); err != nil || answer.Code != 0 || answer.Output != want {
			t.Errorf("git %s: got %+v %v", question, answer, err)
		}
	}
	for _, question := range []string{"describe", "rev-parse HEAD", "ls-files"} {
		if answer, err := c.ask("", "", strings.Split(question, " ")...); !errors.Is(err, ErrNoDescription) {
			t.Errorf("git %s: got %+v %v", question, answer, err)
		}
	}
	// A build created this one.
	c.write(map[string]string{".git/HEAD": "ref: refs/heads/main\n"})
	if answer, err := c.ask("", "", "describe"); err == nil || errors.Is(err, ErrNoDescription) {
		t.Errorf("got %+v %v for a repository of a build", answer, err)
	}
}

func TestMerges(t *testing.T) {
	c := newCheckout(t)
	c.setUp("checkout -q -b other v1.0", "commit -q --allow-empty -m Other", "merge -q -m Merge main")
	c.describe()
	c.compare("", "describe --tags", "describe --tags --long --match v*", "rev-list --count HEAD", "rev-list --count v1.0..HEAD")
	for _, question := range []string{"log --first-parent --format=%h", "log --no-merges --format=%h", "rev-list --count --first-parent HEAD"} {
		var unanswered *Unanswered
		if answer, err := c.ask("", "", strings.Split(question, " ")...); !errors.As(err, &unanswered) {
			t.Errorf("git %s: got %+v %v", question, answer, err)
		}
	}
}

func TestSubmodules(t *testing.T) {
	c := newCheckout(t)
	if answer, err := c.ask("", "", "submodule", "update", "--init", "lib"); err != nil || answer.Code != 1 {
		t.Errorf("got %+v %v for a submodule that isn't there", answer, err)
	}
	if err := os.MkdirAll(filepath.Join(c.root, "lib/.git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if answer, err := c.ask("", "", "submodule", "update", "--init", "lib"); err != nil || answer.Code != 0 {
		t.Errorf("got %+v %v for a submodule that is there", answer, err)
	}
}
