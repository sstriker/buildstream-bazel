// git-stand-in takes the place of git while an element gets converted, so that
// the conversion doesn't need a repository, or for git to be built.
//
// Usage:
//
//	git-stand-in --describe <directory> <file>
//
// This writes a description of all repositories in a directory to a file, by the
// path of the checkout. That uses the actual git.
//
// In a sandbox, git has to be a link to this program. Its directory has:
//
//	descriptions.json  that file, unless it is not known yet whether anything
//	                   needs it
//	sources            the path of the directory in the sandbox
//	unanswered         if it doesn't suffice, a line of JSON for each question
//	                   with the arguments, the reason, and whether what is needed
//	                   is a "description" or the "repository"
//
// See internal/gitstandin for which questions it can answer.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/gitstandin"
	"github.com/sstriker/buildstream-bazel/internal/placeholder"
)

func main() {
	if len(os.Args) == 4 && os.Args[1] == "--describe" && filepath.Base(os.Args[0]) != "git" {
		if err := describe(os.Args[2], os.Args[3]); err != nil {
			fmt.Fprintf(os.Stderr, "git-stand-in: %v\n", err)
			os.Exit(1)
		}
		return
	}
	code, err := answer()
	if err != nil {
		fmt.Fprintf(os.Stderr, "fatal: git-stand-in: %v\n", err)
		code = 128
	}
	os.Exit(code)
}

func describe(root, output string) error {
	result := map[string]*gitstandin.Repository{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.Name() != ".git" {
			return err
		}
		checkout := filepath.Dir(path)
		name, err := filepath.Rel(root, checkout)
		if err != nil {
			return err
		}
		if result[name], err = gitstandin.Describe(checkout); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if entry.IsDir() {
			return fs.SkipDir
		}
		return nil
	})
	if err != nil {
		return err
	}
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return os.WriteFile(output, data, 0o644)
}

// question is what this stores about one that it has no answer to.
type question struct {
	Arguments []string `json:"argv"`
	Directory string   `json:"cwd"`
	Needs     string   `json:"needs"`
	Reason    string   `json:"reason"`
}

func answer() (int, error) {
	executable, err := os.Executable()
	if err != nil {
		return 0, err
	}
	directory := filepath.Dir(executable)
	repositories, err := load(directory)
	if err != nil {
		return 0, err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return 0, err
	}
	// The name can have symlinks if the shell set it.
	if cwd, err = filepath.EvalSymlinks(cwd); err != nil {
		return 0, err
	}
	asked := &gitstandin.Question{
		Arguments: os.Args[1:], Directory: cwd, Environment: os.Getenv, Input: os.Stdin, Repositories: repositories,
	}
	result, err := asked.Ask()
	if err != nil {
		missing := question{Arguments: os.Args[1:], Directory: cwd, Needs: "repository", Reason: err.Error()}
		if errors.Is(err, gitstandin.ErrNoDescription) {
			missing.Needs = "description"
		}
		return 0, errors.Join(err, placeholder.Log(filepath.Join(directory, "unanswered"), missing))
	}
	if result.Message != "" {
		fmt.Fprintln(os.Stderr, result.Message)
	}
	_, err = io.WriteString(os.Stdout, result.Output)
	return result.Code, err
}

func load(directory string) (map[string]*gitstandin.Repository, error) {
	file, err := os.Open(filepath.Join(directory, "descriptions.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	root, err := os.ReadFile(filepath.Join(directory, "sources"))
	if err != nil {
		return nil, err
	}
	described := map[string]*gitstandin.Repository{}
	if err := json.NewDecoder(file).Decode(&described); err != nil {
		return nil, err
	}
	result := map[string]*gitstandin.Repository{}
	for name, repository := range described {
		result[filepath.Join(strings.TrimSpace(string(root)), name)] = repository
	}
	return result, nil
}
