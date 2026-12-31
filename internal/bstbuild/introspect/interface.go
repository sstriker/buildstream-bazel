package introspect

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/narrow"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/patterns"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// bundle is what a converter tells about the files that it installs.
type bundle struct {
	Placeholders map[string]string   `json:"placeholders"`
	Generated    map[string]string   `json:"generated"`
	Needed       map[string][]string `json:"needed"`
}

// Interface is what makes an artifact an interface.
type Interface struct {
	// Directory is where the artifact is.
	Directory string
	// Placeholders has the kinds of files, by their path.
	Placeholders map[string]string
	// Generated has the labels of those that targets write.
	Generated map[string]string
	// Needed has the libraries of the same element that others need.
	Needed map[string][]string
	// Targets has the labels of what builds files, or has their contents.
	Targets map[string]string
}

var (
	librariesOf = regexp.MustCompile(`@(bst_\w+)//:library_`)
	outputsOf   = regexp.MustCompile(`(?ms)^    outs = \[(.*?)\]`)
	needsHeader = patterns.Full(`usr/(?:include|lib)/.*\.(?:h|hh|hpp|hxx|inc)`)
)

// install runs the other commands, which install the bundle and may alter it.
func (c *Conversion) install() error {
	if err := files.WriteProgram(c.Directory+"/bin/ninja", format(ninjaScript, bstbuild.Tracked, "/usr/bin/ninja")); err != nil {
		return err
	}
	for _, command := range c.remaining {
		var wrapper []string
		if c.HasIntegrated() {
			wrapper = c.TrackMarked()
		}
		if err := c.Observer.Execute(command, c.environment, c.Element.Directory, wrapper); err != nil {
			c.Log("There is no interface: %v", err)
			return nil
		}
	}
	c.Stage.Forget()
	if copied, err := c.reportCopied(); copied || err != nil {
		return err
	}
	result, err := c.CollectInstalled()
	if err != nil {
		return err
	}
	bundle, err := c.readBundle()
	if err != nil {
		return err
	}
	var buildFiles map[string]string
	if err := pyjson.ReadFile(c.Output+"/build_files.json", &buildFiles); err != nil {
		return err
	}
	if err := c.addPlaceholders(result, bundle, outputs(buildFiles)); err != nil {
		return err
	}
	return c.FinishInterface(result, buildFiles)
}

// reportCopied is the same as ReportNeeded, for commands that install what integration
// commands create, or read it.
func (c *Conversion) reportCopied() (bool, error) {
	if !c.HasIntegrated() {
		return false, nil
	}
	root, err := c.InstallRoot()
	if err != nil {
		return false, err
	}
	copied, err := c.Used()
	if err != nil {
		return false, err
	}
	maps.DeleteFunc(copied, func(name string, _ bool) bool { return !strings.HasPrefix(name, bstbuild.IntegrationPrefix) })
	if err := files.Visit(root, func(name string, _ fs.DirEntry) error {
		if program := bstbuild.IntegrationPlaceholder(root + "/" + name); program != "" {
			copied[program] = true
		}
		return nil
	}); err != nil || len(copied) == 0 {
		return false, err
	}
	return true, c.WriteNeeded(c.Output+"/needed.json", copied)
}

// CollectInstalled moves what got installed to the output, as an artifact.
func (c *Conversion) CollectInstalled() (*Interface, error) {
	result := &Interface{
		Directory: c.Output + "/interface", Placeholders: map[string]string{},
		Generated: map[string]string{}, Needed: map[string][]string{}, Targets: map[string]string{},
	}
	if err := os.Mkdir(result.Directory, 0o755); err != nil {
		return nil, err
	}
	root, err := c.InstallRoot()
	if err != nil {
		return nil, err
	}
	return result, artifact.Collect(root, result.Directory, c.Element.Public)
}

// Files returns the paths of those that got installed.
func (i *Interface) Files() ([]string, error) {
	return (&artifact.Artifact{Path: i.Directory}).Files()
}

func (c *Conversion) readBundle() (*bundle, error) {
	result := &bundle{Placeholders: map[string]string{}, Generated: map[string]string{}, Needed: map[string][]string{}}
	if artifact.Exists(c.Directory + "/bundle.json") {
		return result, readJSON(c.Directory+"/bundle.json", result)
	}
	reports, err := filepath.Glob(c.Directory + "/report.*")
	if err != nil {
		return nil, err
	}
	for _, name := range reports {
		// This merges the maps.
		if err := readJSON(name, &struct {
			Bundle *bundle `json:"bundle"`
		}{result}); err != nil {
			return nil, err
		}
	}
	return result, nil
}

// addPlaceholders determines which files that got installed are placeholders.
func (c *Conversion) addPlaceholders(result *Interface, bundle *bundle, outputs map[string]string) error {
	// Commands may have moved files.
	originals := map[string]string{}
	for _, name := range artifact.SortedKeys(bundle.Placeholders) {
		originals[path.Base(name)] = name
	}
	moved := map[string]string{}
	hasCode := artifact.Exists(c.Sources + "/has_code")
	installed, err := result.Files()
	if err != nil {
		return err
	}
	for _, name := range installed {
		full := result.Directory + "/files/" + name
		if !hasCode && narrow.Code.MatchString(path.Base(name)) && !strings.HasPrefix(name, "usr/lib/debug/") {
			// Only a part of it is left.
			if err := os.Truncate(full, 0); err != nil {
				return err
			}
			result.Placeholders[name] = "file"
			continue
		}
		original := originals[path.Base(name)]
		info, err := os.Stat(full)
		if err != nil {
			return err
		}
		if original == "" || info.Size() > 0 {
			continue
		}
		result.Placeholders[name] = bundle.Placeholders[original]
		moved[original] = name
		if label := outputs[bundle.Generated[original]]; label != "" {
			result.Generated[name] = label
		}
	}
	for original, others := range bundle.Needed {
		if name := moved[original]; name != "" {
			result.Needed[name] = []string{}
			for _, other := range others {
				if moved[other] != "" {
					result.Needed[name] = append(result.Needed[name], moved[other])
				}
			}
		}
	}
	return nil
}

// FinishInterface writes what makes the artifact an interface.
func (c *Conversion) FinishInterface(result *Interface, buildFiles map[string]string) error {
	repositories := set{}
	for _, text := range buildFiles {
		for _, match := range librariesOf.FindAllStringSubmatch(text, -1) {
			repositories[match[1]] = true
		}
	}
	uses := []string{}
	for _, name := range artifact.SortedKeys(c.Options.Repositories) {
		if repositories[c.Options.Repositories[name]] {
			uses = append(uses, name)
		}
	}
	if err := result.writeLists(uses); err != nil {
		return err
	}
	complete, err := result.isComplete(buildFiles["."])
	if err != nil || !complete {
		return err
	}
	return os.WriteFile(result.Directory+"/complete", nil, 0o644)
}

func (i *Interface) writeLists(uses []string) error {
	for name, value := range map[string]any{
		"placeholders": i.Placeholders, "generated": i.Generated, "needed": i.Needed, "targets": i.Targets, "uses": uses,
	} {
		if err := pyjson.WriteFile(i.Directory+"/"+name+".json", value); err != nil {
			return err
		}
	}
	return nil
}

// Write writes what makes the artifact an interface, given the names of elements with
// libraries that it uses. It is for those whose dependents get to know which files need more.
func (i *Interface) Write(uses []string) error {
	if err := i.writeLists(uses); err != nil {
		return err
	}
	for name := range i.Placeholders {
		if needsHeader.MatchString(name) {
			return nil
		}
	}
	return os.WriteFile(i.Directory+"/complete", nil, 0o644)
}

// outputs returns the labels of files that rules write, by path.
func outputs(buildFiles map[string]string) map[string]string {
	result := map[string]string{}
	for directory, text := range buildFiles {
		label := directory
		if label == "." {
			label = ""
		}
		for _, rule := range genrules.FindAllString(text, -1) {
			match := outputsOf.FindStringSubmatch(rule)
			if match == nil {
				continue
			}
			for _, name := range quoted.FindAllStringSubmatch(match[1], -1) {
				result[path.Join(directory, name[1])] = fmt.Sprintf("//%s:%s", label, name[1])
			}
		}
	}
	return result
}

// isComplete returns whether elements that use this one can be compiled without its artifact.
func (i *Interface) isComplete(buildFile string) (bool, error) {
	installed, err := i.Files()
	if err != nil {
		return false, err
	}
	// These use Python packages as installed, unless there is a target for each.
	converted := !slices.ContainsFunc(installed, func(name string) bool {
		match := patterns.Distribution.FindStringSubmatch(name)
		return isDistribution(match) && !strings.Contains(buildFile, `"`+patterns.DistributionTarget(match[2])+`"`)
	})
	for name := range i.Placeholders {
		if strings.Contains(name, "/site-packages/") && !converted {
			return false, nil
		}
		if needsHeader.MatchString(name) && i.Generated[name] == "" {
			return false, nil
		}
	}
	return true, nil
}
