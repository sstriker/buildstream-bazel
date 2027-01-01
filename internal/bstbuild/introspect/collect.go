package introspect

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/binaries"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/patterns"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

var (
	// Words matches those that could be names of programs.
	Words = regexp.MustCompile(`[\w.+-]+`)

	scripts = patterns.Full(`.*\.(?:py|sh|pl|in)|[^.]+`)
	// These need the libraries of any dependency.
	linking = set{
		"cc": true, "gcc": true, "g++": true, "c++": true, "clang": true, "ld": true,
		"g-ir-scanner": true, "g-ir-compiler": true, "vapigen": true,
	}
	libraryDirectories = []string{"/usr/lib/x86_64-linux-gnu", "/usr/lib"}

	genrules = regexp.MustCompile(`(?ms)^genrule\(.*?^\)`)
	written  = regexp.MustCompile(`(?ms)^    (?:name|out|outs|programs) = (\[.*?\]|\{.*?\}|.*?),$`)
	quoted   = regexp.MustCompile(`"([^"\n]+)"`)
)

// Collect writes the output, given what the converter wrote.
func (c *Conversion) Collect() error {
	if artifact.Exists(c.Directory + "/failure.json") {
		return files.Copy(c.Directory+"/failure.json", c.Output+"/failure.json")
	}
	status, err := os.ReadFile(c.Directory + "/status")
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(status)) != "0" {
		return c.writeConverterError()
	}
	// Labels are for the repository of the element, not for the main one.
	prefix := regexp.MustCompile(`"//` + regexp.QuoteMeta(c.Options.PackagePath) + `(?:/|([:"]))`)
	buildFiles := map[string]string{}
	root := c.Directory + "/files"
	if err := files.Visit(root, func(name string, entry fs.DirEntry) error {
		if entry.Name() != "BUILD.bazel" {
			return nil
		}
		data, err := os.ReadFile(root + "/" + name)
		buildFiles[path.Dir(name)] = prefix.ReplaceAllString(string(data), `"//$1`)
		return err
	}); err != nil {
		return err
	}
	if err := c.collectChanged(buildFiles); err != nil {
		return err
	}
	report, err := c.report()
	if err != nil {
		return err
	}
	data, err := pyjson.Marshal(report)
	if err != nil {
		return err
	}
	if err := os.WriteFile(c.Output+"/report.json", prefix.ReplaceAll(data, []byte(`"//$1`)), 0o644); err != nil {
		return err
	}
	if err := pyjson.WriteFile(c.Output+"/build_files.json", buildFiles); err != nil {
		return err
	}
	texts := []string{}
	for _, name := range artifact.SortedKeys(buildFiles) {
		texts = append(texts, buildFiles[name])
	}
	text := strings.Join(texts, "\n")
	sufficing, err := c.sufficing(text)
	if err != nil {
		return err
	}
	sufficing = slices.DeleteFunc(sufficing, c.Hooks.UsesLibraries(text))
	return pyjson.WriteFile(c.Output+"/sandbox.json", sufficing)
}

func (c *Conversion) writeConverterError() error {
	data, err := os.ReadFile(c.Directory + "/log")
	if err != nil {
		return err
	}
	// The build system's messages come first.
	message := strings.TrimSpace(string(data))
	message = strings.TrimSpace(message[max(strings.LastIndex(message, "\nconvert-element-"), len(message)-4000, 0):])
	return c.WriteFailure(&Failure{2, "converter-error", message[:min(len(message), 1000)]})
}

// report returns what converters tell in several files, in the format of report.json.
func (c *Conversion) report() (map[string]any, error) {
	result := map[string]any{"exports": []any{}, "targets": []any{}}
	for _, name := range []string{"report", "exports"} {
		err := readJSON(c.Directory+"/"+name+".json", &result)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	if name := c.Directory + "/not_installed.json"; artifact.Exists(name) {
		var labels []any
		if err := readJSON(name, &labels); err != nil {
			return nil, err
		}
		result["not_installed"] = labels
	}
	delete(result, "bundle")
	elements, _ := result["elements"].([]any)
	delete(result, "elements")
	exports, _ := result["exports"].([]any)
	for _, element := range elements {
		fields, _ := element.(map[string]any)
		others, _ := fields["exports"].([]any)
		exports = append(exports, others...)
	}
	result["exports"] = exports
	headers, err := c.Hooks.UsedHeaders()
	result["headers"] = headers
	return result, err
}

// collectChanged copies the files that targets use, but that aren't like this in the sources.
func (c *Conversion) collectChanged(buildFiles map[string]string) error {
	root, err := c.SourceRoot()
	if err != nil {
		return err
	}
	for directory, text := range buildFiles {
		outputs := set{}
		for _, match := range written.FindAllStringSubmatch(text, -1) {
			for _, name := range quoted.FindAllStringSubmatch(match[1], -1) {
				outputs[name[1]] = true
			}
		}
		for _, match := range quoted.FindAllStringSubmatch(text, -1) {
			if outputs[match[1]] {
				continue
			}
			outputs[match[1]] = true
			name := path.Clean(directory + "/" + match[1])
			if changed, err := c.isChanged(name, root+"/"+name); err != nil {
				return err
			} else if !changed {
				continue
			}
			if err := files.Copy(root+"/"+name, c.Output+"/changed/"+name); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *Conversion) isChanged(name, full string) (bool, error) {
	info, err := os.Lstat(full)
	if err != nil || !info.Mode().IsRegular() || strings.HasPrefix(name, "../") {
		return false, nil
	}
	source := c.Hooks.Original(name)
	info, err = os.Lstat(source)
	if err != nil {
		return true, nil
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return false, nil
	}
	if same, err := files.Equal(full, source); same || err != nil {
		return false, err
	}
	// Not all is left of the code in sources, so changes to that can't be used.
	lacks, err := c.Hooks.LacksCode(name, full)
	return !lacks, err
}

// words returns all words that could be names of programs which rules run.
func (c *Conversion) words(rules []string) (map[string]bool, error) {
	result := set{}
	add := func(text string) {
		for _, word := range Words.FindAllString(text, -1) {
			result[word] = true
		}
	}
	for _, rule := range rules {
		add(rule)
	}
	root, err := c.SourceRoot()
	if err != nil {
		return nil, err
	}
	// Scripts may run others.
	return result, files.Visit(root, func(name string, entry fs.DirEntry) error {
		if !entry.Type().IsRegular() || !scripts.MatchString(entry.Name()) {
			return nil
		}
		data, err := os.ReadFile(root + "/" + name)
		add(string(data))
		return err
	})
}

// interfaceNames returns the elements that are there as an interface.
func (c *Conversion) interfaceNames() []string {
	result := []string{}
	for _, name := range artifact.SortedKeys(c.Artifacts) {
		if c.Artifacts[name].Interface != nil {
			result = append(result, name)
		}
	}
	return result
}

// sufficing returns names of elements of which the commands in build files don't need
// anything that has to be built.
func (c *Conversion) sufficing(text string) ([]string, error) {
	interfaces := c.interfaceNames()
	rules := genrules.FindAllString(text, -1)
	if len(interfaces) == 0 || len(rules) == 0 {
		return interfaces, nil
	}
	for _, rule := range rules {
		for _, word := range Words.FindAllString(rule, -1) {
			if linking[word] {
				return []string{}, nil
			}
		}
	}
	programs, err := c.Hooks.Programs(rules)
	if err != nil {
		return nil, err
	}
	needed := set{}
	if err := c.Placeholders(func(element, name, kind string) {
		// Scripts may import any module, also by way of others.
		if programs[path.Base(name)] || strings.Contains(name, "/site-packages/") && kind != "file" {
			needed[element] = true
		}
	}); err != nil {
		return nil, err
	}
	if err := c.addLoaded(needed, programs, interfaces); err != nil {
		return nil, err
	}
	// Their own libraries need to exist as well.
	for queue := artifact.SortedKeys(needed); len(queue) > 0; {
		a := c.Artifacts[queue[len(queue)-1]]
		queue = queue[:len(queue)-1]
		if a.Interface == nil {
			continue
		}
		for _, name := range a.Interface.Uses {
			if other := c.Artifacts[name]; other != nil && other.Interface != nil && !needed[name] {
				needed[name] = true
				queue = append(queue, name)
			}
		}
	}
	result := []string{}
	for _, name := range interfaces {
		if !needed[name] {
			result = append(result, name)
		}
	}
	return result, nil
}

// addLoaded adds the elements with libraries that programs load, including those of
// modules of the interpreters.
func (c *Conversion) addLoaded(needed, programs set, interfaces []string) error {
	libraries := map[string]string{}
	for _, name := range interfaces {
		a := c.Artifacts[name]
		for _, paths := range [][]string{artifact.SortedKeys(a.Interface.Placeholders), artifact.SortedKeys(a.Links)} {
			for _, file := range paths {
				if base := path.Base(file); libraries[base] == "" {
					libraries[base] = name
				}
			}
		}
	}
	directory, err := c.locate("/usr/bin")
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	var queue []string
	for _, entry := range entries {
		if programs[entry.Name()] {
			queue = append(queue, directory+"/"+entry.Name())
		}
	}
	if directory, err = c.locate("/usr/lib"); err != nil {
		return err
	}
	modules, err := filepath.Glob(directory + "/python3*/lib-dynload/*.so")
	if err != nil {
		return err
	}
	seen := set{}
	for queue = append(queue, modules...); len(queue) > 0; {
		name := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if !artifact.IsFile(name) {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		loaded, _ := binaries.Needed(data)
		for _, library := range loaded {
			if element := libraries[library]; element != "" {
				needed[element] = true
				continue
			}
			if seen[library] {
				continue
			}
			seen[library] = true
			for _, directory := range libraryDirectories {
				full, err := c.Stage.Locate(directory + "/" + library)
				if err != nil {
					return err
				}
				queue = append(queue, full)
			}
		}
	}
	return nil
}
