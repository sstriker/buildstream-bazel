package gitstandin

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Version is what this tells that it is. Its output is that of this version.
const Version = "2.43.0"

// ErrNoDescription is for questions about a repository that lacks a description.
var ErrNoDescription = errors.New("the repository has no description")

// Unanswered is for questions that only the actual git can answer.
type Unanswered struct{ Reason string }

func (u *Unanswered) Error() string { return u.Reason }

func unanswered(format string, arguments ...any) error {
	return &Unanswered{fmt.Sprintf(format, arguments...)}
}

// failure is an answer: the actual git fails as well.
type failure struct {
	code    int
	message string
	output  string
}

func (f *failure) Error() string { return f.message }

func fatal(format string, arguments ...any) error {
	return &failure{code: 128, message: "fatal: " + fmt.Sprintf(format, arguments...)}
}

// Question is an invocation of git.
type Question struct {
	Arguments   []string
	Directory   string
	Environment func(string) string
	Input       io.Reader
	// Repositories are those that have a description, by the path of the checkout.
	Repositories map[string]*Repository
}

// Answer is what git would do.
type Answer struct {
	Output, Message string
	Code            int
}

// call is a question after its options that precede the command.
type call struct {
	*Question
	command   string
	arguments []string
	settings  map[string]string
	// top is the checkout, and git its repository.
	top, git string
	// prefix is the path of the directory in the checkout, with a slash if any.
	prefix string
	// cannot tells why there is no repository, for commands that need one.
	cannot error
	actual *Repository
}

type command func(*call) (string, error)

// commands are those that this may know the answer to. This is a function, as
// they refer to it.
func commands() map[string]command {
	return map[string]command{
		"branch":       (*call).branch,
		"cat-file":     (*call).catFile,
		"check-attr":   (*call).checkAttributes,
		"clone":        network,
		"config":       (*call).config,
		"describe":     (*call).describe,
		"diff":         (*call).noChanges,
		"diff-files":   (*call).noChanges,
		"diff-index":   (*call).noChanges,
		"fetch":        network,
		"log":          (*call).log,
		"ls-files":     (*call).listFiles,
		"ls-remote":    network,
		"ls-tree":      (*call).listTree,
		"pull":         network,
		"remote":       (*call).remote,
		"rev-list":     (*call).listRevisions,
		"rev-parse":    (*call).parseRevisions,
		"rm":           (*call).remove,
		"show":         (*call).show,
		"status":       (*call).status,
		"submodule":    (*call).submodule,
		"symbolic-ref": (*call).symbolicReference,
		"tag":          (*call).tag,
		"update-index": (*call).updateIndex,
		"version":      version,
	}
}

// Ask returns what git would do. The error is either ErrNoDescription, or
// Unanswered.
func (q *Question) Ask() (Answer, error) {
	c := &call{Question: q, settings: map[string]string{}}
	output, err := "", c.parse()
	if err == nil {
		if answer := commands()[c.command]; answer != nil {
			output, err = answer(c)
		} else {
			err = unanswered("there is no answer to git %s", c.command)
		}
	}
	var fails *failure
	if errors.As(err, &fails) {
		return Answer{Output: fails.output, Message: fails.message, Code: fails.code}, nil
	}
	return Answer{Output: output}, err
}

func version(*call) (string, error) {
	return "git version " + Version + "\n", nil
}

// network is for commands that need one, as builds have none.
func network(c *call) (string, error) {
	return "", fatal("unable to access a repository for git %s, as builds have no network", c.command)
}

// parse finds the command and the repository.
func (c *call) parse() error {
	workTree, gitDirectory := c.Environment("GIT_WORK_TREE"), c.Environment("GIT_DIR")
	arguments := newArguments(c.Arguments)
	for c.command == "" {
		argument, ok := arguments.next()
		if !ok {
			return unanswered("there is no command")
		}
		name, value := argument, ""
		if strings.HasPrefix(argument, "--") {
			name, value, _ = strings.Cut(argument, "=")
		}
		if value == "" && (name == "-C" || name == "-c" || name == "--git-dir" || name == "--work-tree") {
			value, _ = arguments.next()
		}
		switch name {
		case "-C":
			c.Directory = absolute(c.Directory, value)
		case "-c":
			key, setting, _ := strings.Cut(value, "=")
			c.settings[strings.ToLower(key)] = setting
		case "--git-dir":
			gitDirectory = value
		case "--work-tree":
			workTree = value
		case "--no-pager", "-P", "--no-optional-locks", "--no-replace-objects":
		case "--version", "-v":
			c.command = "version"
		default:
			if strings.HasPrefix(name, "-") {
				return unanswered("there is no answer to git %s", name)
			}
			c.command = name
		}
	}
	c.arguments = arguments.rest
	c.cannot = c.find(workTree, gitDirectory)
	return nil
}

// find looks for the repository like git does.
func (c *call) find(workTree, gitDirectory string) error {
	if gitDirectory != "" {
		c.git = absolute(c.Directory, gitDirectory)
		// This is what git does as well, even in a subdirectory.
		c.top = absolute(c.Directory, workTree)
		if !isDirectory(c.git) {
			return fatal("not a git repository: '%s'", gitDirectory)
		}
		if filepath.Base(c.git) != ".git" {
			return unanswered("%s is not the repository of a checkout", c.git)
		}
	} else {
		for c.top = c.Directory; !exists(c.top + "/.git"); c.top = filepath.Dir(c.top) {
			if c.top == "/" {
				return fatal("not a git repository (or any of the parent directories): .git")
			}
		}
		c.git = c.top + "/.git"
		if workTree != "" {
			c.top = absolute(c.Directory, workTree)
		}
	}
	prefix, err := filepath.Rel(c.top, c.Directory)
	if err != nil || prefix == ".." || strings.HasPrefix(prefix, "../") {
		return unanswered("%s is not in %s", c.Directory, c.top)
	}
	if prefix != "." {
		c.prefix = prefix + "/"
	}
	c.actual = c.Repositories[filepath.Dir(c.git)]
	return nil
}

// repository returns the description, for commands that depend on what it has.
func (c *call) repository() (*Repository, error) {
	if c.cannot != nil {
		return nil, c.cannot
	}
	if c.actual == nil {
		// Something else than BuildStream may have created it.
		if entries, err := os.ReadDir(c.git); err != nil || len(entries) > 0 {
			return nil, unanswered("%s is not a repository of the sources", c.git)
		}
		return nil, ErrNoDescription
	}
	return c.actual, nil
}

// absolute returns a path without symlinks, as git does.
func absolute(directory, path string) string {
	if !filepath.IsAbs(path) {
		path = filepath.Join(directory, path)
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func isDirectory(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
