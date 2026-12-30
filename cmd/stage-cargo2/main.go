// stage-cargo2 stages sources of the kind cargo2 of
// buildstream-plugins-community: it vendors crates, and tells cargo to use
// these. See internal/bstbuild/source for its arguments.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/source"
)

type crate struct {
	Name    string            `json:"name"`
	Version string            `json:"version"`
	SHA256  *string           `json:"sha256"`
	Commit  string            `json:"commit"`
	Repo    string            `json:"repo"`
	Query   map[string]string `json:"query"`
}

type crates struct {
	VendorDir string  `json:"vendor_dir"`
	Registry  string  `json:"registry"`
	Files     []crate `json:"files"`
}

type table = map[string]any

func main() {
	var description crates
	source.Program(&description, func(s *source.Stager, download, destination string) error {
		return vendor(&description, s.Checkout, download, destination)
	})
}

func vendor(description *crates, checkout func(commit, download, destination string) error, download, destination string) error {
	directory := filepath.Join(destination, description.VendorDir)
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return err
	}
	const vendored = "vendored-sources"
	sources := table{
		"crates-io": table{"registry": description.Registry, "replace-with": vendored},
		vendored:    table{"directory": description.VendorDir},
	}
	for i := range description.Files {
		c, input := &description.Files[i], fmt.Sprintf("%s/%d", download, i)
		target := directory + "/" + c.Name + "-" + c.Version
		if artifact.Exists(target) {
			return fmt.Errorf("cargo does not support vendoring %s-%s twice", c.Name, c.Version)
		}
		if c.Commit == "" {
			if err := source.Unpack(input+"/file", directory, new(string), nil); err != nil {
				return err
			}
		} else {
			if err := stageCommit(c, checkout, input, target); err != nil {
				return err
			}
			section := table{"git": c.Repo, "replace-with": vendored}
			query := url.Values{}
			for name, value := range c.Query {
				section[name] = value
				query.Set(name, value)
			}
			name := "git+" + c.Repo
			if len(query) > 0 {
				name += "?" + query.Encode()
			}
			sources[name] = section
		}
		checksum, err := json.Marshal(table{"files": table{}, "package": c.SHA256})
		if err != nil {
			return err
		}
		if err := os.WriteFile(target+"/.cargo-checksum.json", checksum, 0o644); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(destination+"/.cargo", 0o755); err != nil {
		return err
	}
	return writeTOML(destination+"/.cargo/config.toml", table{"source": sources})
}

func readTOML(path string) (table, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	result := table{}
	if err := toml.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return result, nil
}

func writeTOML(path string, config table) error {
	data, err := toml.Marshal(config)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// stageCommit stages the directory of a repository that has a crate.
func stageCommit(c *crate, checkout func(commit, download, destination string) error, download, target string) error {
	temporary := target + "-tmp"
	if err := os.Mkdir(temporary, 0o755); err != nil {
		return err
	}
	if err := checkout(c.Commit, download, temporary); err != nil {
		return err
	}
	if err := os.RemoveAll(temporary + "/.git"); err != nil {
		return err
	}
	root, err := readTOML(temporary + "/Cargo.toml")
	if err != nil {
		return err
	}
	found, config, err := findCrate(temporary, c.Name)
	if err != nil {
		return err
	}
	if config == nil {
		return fmt.Errorf("%s has no crate %s", c.Repo, c.Name)
	}
	if workspace, ok := root["workspace"].(table); ok {
		if err := inherit(config, workspace); err != nil {
			return fmt.Errorf("%s: %w", c.Name, err)
		}
		if err := writeTOML(found+"/Cargo.toml", config); err != nil {
			return err
		}
	}
	if err := os.Rename(found, target); err != nil {
		return err
	}
	return os.RemoveAll(temporary)
}

// findCrate returns the first directory that has a crate, starting at those
// that others are in.
func findCrate(directory, name string) (string, table, error) {
	if artifact.IsFile(directory + "/Cargo.toml") {
		config, err := readTOML(directory + "/Cargo.toml")
		if err != nil {
			return "", nil, err
		}
		if get(config, "package")["name"] == name {
			return directory, config, nil
		}
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return "", nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			if found, config, err := findCrate(directory+"/"+entry.Name(), name); err != nil || config != nil {
				return found, config, err
			}
		}
	}
	return "", nil, nil
}

func get(config table, name string) table {
	result, _ := config[name].(table)
	return result
}

// inherit resolves references to the workspace, of which the crate loses
// sight.
func inherit(config, workspace table) error {
	tables := []table{config}
	for _, target := range get(config, "target") {
		if t, ok := target.(table); ok {
			tables = append(tables, t)
		}
	}
	for _, t := range tables {
		for _, key := range []string{"dependencies", "dev-dependencies", "build-dependencies"} {
			for name, details := range get(t, key) {
				if err := inheritDependency(name, details, get(workspace, "dependencies")); err != nil {
					return err
				}
			}
		}
	}
	fields := get(config, "package")
	for key, value := range fields {
		if t, ok := value.(table); ok && t["workspace"] != nil {
			shared, ok := get(workspace, "package")[key]
			if !ok {
				return fmt.Errorf("the workspace has no %s", key)
			}
			fields[key] = shared
		}
	}
	if get(config, "lints")["workspace"] == true && workspace["lints"] != nil {
		config["lints"] = workspace["lints"]
	}
	return nil
}

func inheritDependency(name string, details any, workspace table) error {
	dependency, ok := details.(table)
	if !ok || dependency["workspace"] == nil {
		return nil
	}
	inherits := dependency["workspace"] == true
	delete(dependency, "workspace")
	if !inherits {
		return nil
	}
	var shared table
	switch value := workspace[name].(type) {
	case table:
		shared = value
	case string:
		shared = table{"version": value}
	default:
		return errors.New("the workspace has no dependency " + strings.TrimSpace(name))
	}
	features := []any{}
	for _, t := range []table{shared, dependency} {
		list, _ := t["features"].([]any)
		features = append(features, list...)
	}
	maps.Copy(dependency, shared)
	if len(features) > 0 {
		dependency["features"] = features
	}
	return nil
}
