package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// splitContext writes the build context as two layers: complete, and narrowed.
func splitContext(o *options) error {
	var root string
	if err := json.Unmarshal(o.Context, &root); err != nil {
		return err
	}
	files := map[string]string{}
	err := filepath.WalkDir(root, func(full string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name := normalize(strings.TrimPrefix(full, root))
		if info, err := os.Stat(full); err == nil && info.Mode().IsRegular() && !excluded(name, o.Exclude) {
			files[name] = full
		}
		return nil
	})
	if err != nil {
		return err
	}
	t, err := contextTree(files)
	if err != nil {
		return err
	}
	if err := writeLayer(filepath.Join(o.Output, "complete.tar"), t); err != nil {
		return err
	}
	if err := narrow(t); err != nil {
		return err
	}
	return writeLayer(filepath.Join(o.Output, "narrowed.tar"), t)
}

// convert runs commands that use CMake, and writes targets instead of building
// anything. The output says why if that isn't possible.
func convert(o *options) error {
	if err := os.Mkdir(o.Output, 0o755); err != nil {
		return err
	}
	err := withTemporary(func(directory string) error {
		return (&conversion{options: o, directory: directory}).run()
	})
	var r refusal
	if !errors.As(err, &r) {
		return err
	}
	if err := os.RemoveAll(o.Output); err != nil {
		return err
	}
	if err := os.Mkdir(o.Output, 0o755); err != nil {
		return err
	}
	return writeJSON(o.Output+"/refused.json", r)
}

type conversion struct {
	*options
	directory string
	copier    *copier
	machine   *machine
}

func (c *conversion) run() error {
	if err := c.stage(); err != nil {
		return err
	}
	for _, s := range c.Steps {
		s.Env = slices.Clone(s.Env)
		for i, e := range s.Env {
			if value, ok := strings.CutPrefix(e, "PATH="); ok {
				s.Env[i] = "PATH=" + shared + "/bin:" + value
			}
		}
		err := c.machine.run(s)
		// A command can fail because of this, but doesn't need to.
		var r refusal
		if readJSON(c.path("refused.json"), &r) == nil {
			return r
		}
		var status *exec.ExitError
		if errors.As(err, &status) {
			return refuse("command-failed", "Exit code %d: %s", status.ExitCode(), s.Args[len(s.Args)-1])
		}
		if err != nil {
			return err
		}
	}
	return c.collect()
}

// path returns that of a file which this shares with build_tool.go.
func (c *conversion) path(name string) string { return filepath.Join(c.directory, "convert", name) }

// stage provides the files that the commands need.
func (c *conversion) stage() error {
	var contextLayer string
	if err := json.Unmarshal(c.Context, &contextLayer); err != nil {
		return err
	}
	context, err := readTree(layer{Archive: contextLayer})
	if err != nil {
		return err
	}
	t, err := readTree(c.Layers...)
	if err != nil {
		return err
	}
	c.copier = newCopier(t, context, nil)
	roots := []string{}
	for _, actions := range c.Copies {
		for _, a := range actions {
			if err := c.copier.apply(a); err != nil {
				return err
			}
			if a.Kind == "copy" && a.Contents {
				root, err := c.copier.tree.resolve(a.Path, true)
				if err != nil {
					return err
				}
				roots = append(roots, "/"+root)
			}
		}
	}
	links := map[string]string{}
	if err := readJSON(c.Links, &links); err != nil {
		return err
	}
	linkNodes := tree{}
	for p, target := range links {
		linkNodes[p] = &node{kind: symlink, target: target}
	}
	for name, nodes := range map[string]tree{"sources": c.copier.added, "links": linkNodes} {
		archive := filepath.Join(c.directory, name+".tar")
		if err := writeLayer(archive, nodes); err != nil {
			return err
		}
		if err := extract([]layer{{Archive: archive}}, filepath.Join(c.directory, name), false); err != nil {
			return err
		}
	}
	if err := c.stageTools(); err != nil {
		return err
	}
	if err := writeJSON(c.path("roots.json"), roots); err != nil {
		return err
	}
	rootFS, err := filepath.Abs(c.RootFS)
	if err != nil {
		return err
	}
	lower := []string{c.directory + "/sources", c.directory + "/links", rootFS}
	c.machine, err = newMachine(c.directory, lower, map[string]string{shared: c.path("")}, nil)
	return err
}

func (c *conversion) stageTools() error {
	files := map[string]string{"tools/convert-element-cmake": c.Converter, "tools/ninja": c.Ninja}
	for _, name := range []string{"cmake", "make", "ninja", "placeholder"} {
		files["bin/"+name] = "/proc/self/exe"
	}
	for name, source := range files {
		if err := os.MkdirAll(filepath.Dir(c.path(name)), 0o755); err != nil {
			return err
		}
		if err := copyFile(source, c.path(name), 0o755); err != nil {
			return err
		}
	}
	return nil
}

// installed is a file of the image that a target builds.
type installed struct {
	Label string `json:"label"`
	Mode  int64  `json:"mode"`
}

// collect writes what the commands and the converter created.
func (c *conversion) collect() error {
	root, err := os.ReadFile(c.path("output/root"))
	if errors.Is(err, fs.ErrNotExist) {
		return refuse("not-used", "No command configures a project")
	}
	if err != nil {
		return err
	}
	labels, err := c.labels()
	if err != nil {
		return err
	}
	nodes, err := changes(c.machine.Upper, owner{}, func(p string) bool {
		return volatile.MatchString(p) || strings.HasSuffix(p, "/"+path.Dir(api))
	})
	if err != nil {
		return err
	}
	for p := range nodes {
		// Only has what this asked CMake for, unless there is anything else.
		if strings.HasSuffix(p, "/"+path.Dir(path.Dir(api))) && !nodes.hasBelow(p) {
			delete(nodes, p)
		}
	}
	built := map[string]installed{}
	for p, n := range nodes {
		target, err := placeholderTarget(n)
		if err != nil {
			return err
		}
		if target == "" {
			continue
		}
		if labels[target] == "" {
			return refuse("no-target", "The converter doesn't provide %s, which is installed as /%s", target, p)
		}
		built[p] = installed{labels[target], n.mode}
	}
	maps.DeleteFunc(nodes, func(p string, _ *node) bool { return built[p].Label != "" })
	// Targets refer to sources by their path in the project.
	sources := map[string]string{}
	for p, origin := range c.copier.origins {
		if directory := normalize(string(root)); below(p, directory) {
			sources[strings.TrimPrefix(strings.TrimPrefix(p, directory), "/")] = origin
		}
	}
	return errors.Join(
		writeLayer(c.Output+"/layer.tar", nodes),
		writeJSON(c.Output+"/built.json", built),
		writeJSON(c.Output+"/sources.json", sources),
		os.CopyFS(c.Output+"/files", os.DirFS(c.path("output/files"))),
	)
}

func (t tree) hasBelow(directory string) bool {
	for p := range t {
		if below(p, directory) {
			return true
		}
	}
	return false
}

// labels returns the targets that the converter wrote by the name in CMake.
func (c *conversion) labels() (map[string]string, error) {
	var exports struct {
		Elements []struct {
			Exports []struct {
				Label  string `json:"bazel_label"`
				Target string `json:"cmake_target"`
			} `json:"exports"`
		} `json:"elements"`
	}
	if err := readJSON(c.path("output/exports.json"), &exports); err != nil {
		return nil, err
	}
	result := map[string]string{}
	for _, element := range exports.Elements {
		for _, e := range element.Exports {
			if strings.HasPrefix(e.Label, ":") {
				// These are relative to the package of the project.
				e.Label = "//" + e.Label
			}
			result[e.Target[strings.LastIndexByte(e.Target, ':')+1:]] = e.Label
		}
	}
	return result, nil
}

// placeholderTarget returns the name of what a file is a placeholder of, if any.
func placeholderTarget(n *node) (string, error) {
	if n.kind != regular {
		return "", nil
	}
	f, err := os.Open(n.content.path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	marker := []byte("#!" + placeholder + "\n")
	start := make([]byte, 4096)
	length, _ := f.Read(start)
	name, ok := bytes.CutPrefix(start[:length], marker)
	if !ok {
		return "", nil
	}
	return string(bytes.TrimSpace(name)), nil
}
