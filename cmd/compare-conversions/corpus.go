package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/bazelbuild/buildtools/build"
)

// archive is what both tags of the corpus extension have.
type archive struct {
	Name        string            `json:"name"`
	Prefixes    map[string]string `json:"prefixes"`
	SHA256      string            `json:"sha256"`
	StripPrefix string            `json:"strip_prefix"`
	URL         string            `json:"url"`
}

// installation is a corpus.install().
type installation struct {
	archive
	Build       bool     `json:"build"`
	Defines     []string `json:"defines"`
	Destination string   `json:"destination"`
}

// toolkit is a corpus.cuda(). bonanza/rules/cuda_toolkit.bzl describes the attributes.
type toolkit struct {
	Components     []string `json:"components"`
	Destination    string   `json:"destination"`
	EmptyLibraries []string `json:"empty_libraries"`
	Name           string   `json:"name"`
	SHA256         string   `json:"sha256"`
	URL            string   `json:"url"`
}

// project is a corpus.project(). bonanza/rules/cmake_project.bzl describes the attributes.
type project struct {
	archive
	CommandSrcs      map[string][]string `json:"command_srcs"`
	ConvertFlags     []string            `json:"convert_flags"`
	Delete           []string            `json:"delete"`
	DiagnoseDefaults bool                `json:"diagnose_defaults"`
	ExtraArchives    map[string][]string `json:"extra_archives"`
	ExtraDeps        map[string][]string `json:"extra_deps"`
	ImportsManifest  string              `json:"imports_manifest"`
	InstallExport    bool                `json:"install_export"`
	PruneSubdirs     []string            `json:"prune_subdirs"`
	QuoteIncludes    []string            `json:"quote_includes"`
	ReplaceLabels    map[string]string   `json:"replace_labels"`
	SourceSubdir     string              `json:"source_subdir"`
	SplitPackages    bool                `json:"split_packages"`
}

// repository returns the name that labels have for the converted project.
func (p *project) repository() string {
	return "@corpus_" + strings.ReplaceAll(p.Name, "-", "_")
}

// options returns what convert-cmake-project reads, as cmake_project() writes them.
func (p *project) options() map[string]any {
	prefixes := map[string]string{}
	for name, directory := range p.Prefixes {
		prefixes[directory] = "@@" + name + "_install//:BUILD.bazel"
	}
	return map[string]any{
		"command_srcs":   p.CommandSrcs,
		"convert_flags":  p.ConvertFlags,
		"element":        p.Name,
		"external_root":  "external/" + p.Name + "/",
		"extra_deps":     p.ExtraDeps,
		"install_export": p.InstallExport,
		"prefixes":       prefixes,
		"prune_subdirs":  p.PruneSubdirs,
		"quote_includes": p.QuoteIncludes,
		"replace_labels": p.ReplaceLabels,
		"source_subdir":  p.SourceSubdir,
		"split_packages": p.SplitPackages,
	}
}

type corpus struct {
	installations map[string]*installation
	projects      []*project
	toolkits      map[string]*toolkit
}

// readCorpus returns what a MODULE.bazel file declares.
func readCorpus(name string) (*corpus, error) {
	data, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	file, err := build.ParseModule(name, data)
	if err != nil {
		return nil, err
	}
	c := &corpus{installations: map[string]*installation{}, toolkits: map[string]*toolkit{}}
	for _, rule := range file.Rules("corpus.cuda") {
		t := &toolkit{}
		if err := decode(rule.Call, t); err != nil {
			return nil, err
		}
		c.toolkits[t.Name] = t
	}
	for _, rule := range file.Rules("corpus.install") {
		i := &installation{Build: true}
		if err := decode(rule.Call, i); err != nil {
			return nil, err
		}
		c.installations[i.Name] = i
	}
	for _, rule := range file.Rules("corpus.project") {
		p := &project{InstallExport: true, SplitPackages: true}
		if err := decode(rule.Call, p); err != nil {
			return nil, err
		}
		c.projects = append(c.projects, p)
	}
	return c, nil
}

// decode sets the fields of a structure to the arguments of a call. It fails for ones that
// there is no field for.
func decode(call *build.CallExpr, into any) error {
	arguments := map[string]any{}
	for _, e := range call.List {
		argument, ok := e.(*build.AssignExpr)
		if !ok {
			return fmt.Errorf("line %d has an argument without a name", begin(e))
		}
		value, err := literal(argument.RHS)
		if err != nil {
			return err
		}
		arguments[argument.LHS.(*build.Ident).Name] = value
	}
	data, err := json.Marshal(arguments)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return fmt.Errorf("line %d: %w", begin(call), err)
	}
	return nil
}

func begin(e build.Expr) int {
	start, _ := e.Span()
	return start.Line
}

// literal returns the value of an expression that doesn't compute anything.
func literal(e build.Expr) (any, error) {
	switch e := e.(type) {
	case *build.StringExpr:
		return e.Value, nil
	case *build.Ident:
		if e.Name == "True" || e.Name == "False" {
			return e.Name == "True", nil
		}
	case *build.ListExpr:
		values := make([]any, len(e.List))
		for i, item := range e.List {
			var err error
			if values[i], err = literal(item); err != nil {
				return nil, err
			}
		}
		return values, nil
	case *build.DictExpr:
		values := map[string]any{}
		for _, item := range e.List {
			key, ok := item.Key.(*build.StringExpr)
			if !ok {
				return nil, fmt.Errorf("line %d has a key that isn't a string", begin(item))
			}
			var err error
			if values[key.Value], err = literal(item.Value); err != nil {
				return nil, err
			}
		}
		return values, nil
	}
	return nil, fmt.Errorf("line %d has an expression that isn't a literal", begin(e))
}
