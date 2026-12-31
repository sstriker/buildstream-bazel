package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// survey has the columns of the table that scripts/run-survey.sh writes.
type survey struct {
	Status     string `json:"status"`
	Rejections int    `json:"rejections"`
	// Blocking leaves out rejections of what only a diagnosis reports.
	Blocking int `json:"blocking"`
	Idioms   int `json:"idioms"`
	Coverage int `json:"coverage"`
	Todos    int `json:"todos"`
}

// readReport reads one that the converter only writes if it has got anything to report.
func readReport(name string, value any) error {
	if err := pyjson.ReadFile("conversion/"+name, value); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func countReports() (*survey, error) {
	var rejections []any
	var idioms, coverage []any
	var todos struct {
		Todos []any `json:"todos"`
	}
	if err := errors.Join(
		readReport("rejections.json", &rejections), readReport("bazel-idiom.json", &idioms),
		readReport("coverage.json", &coverage), readReport("todos.json", &todos),
	); err != nil {
		return nil, err
	}
	result := &survey{Status: "ok", Rejections: len(rejections), Idioms: len(idioms), Coverage: len(coverage), Todos: len(todos.Todos)}
	for _, rejection := range rejections {
		if !strings.Contains(fmt.Sprint(rejection), "treated as empty") {
			result.Blocking++
		}
	}
	return result, nil
}

func writeSurvey(s *survey) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return os.WriteFile("conversion/survey.json", append(data, '\n'), 0o644)
}

// diagnose has the converter report everything that it can't express. If CMake can't
// configure the project, that is a result as well.
func (c *conversion) diagnose() error {
	command, err := c.command()
	if err != nil {
		return err
	}
	command = append(append(command, "--diagnostics"), c.ConvertFlags...)
	command = append(command,
		"--rejections-report", "conversion/rejections.json",
		"--audit-bazel-idiom-report", "conversion/bazel-idiom.json",
		"--audit-coverage-report", "conversion/coverage.json",
		"--conversion-todos-report", "conversion/todos.json",
		"--out-failure", "conversion/failure.json",
		"--out-build", c.root+"/BUILD.survey",
	)
	if err := pyjson.WriteFile("conversion/command.json", command); err != nil {
		return err
	}
	var exit *exec.ExitError
	if err := run("convert.log", command...); errors.As(err, &exit) {
		return writeSurvey(&survey{Status: "failed"})
	} else if err != nil {
		return err
	}
	result, err := countReports()
	if err != nil {
		return err
	}
	return writeSurvey(result)
}
