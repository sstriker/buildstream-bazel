// Package steps converts an element in a fixed number of actions.
//
// Conversions find out while they run which contents of sources they need, or that the
// interface of a dependency doesn't suffice. An action can't ask for more inputs, so there
// are several attempts. Each has two actions:
//
//   - [Provide] has all that a conversion could ask for as input, and copies what the
//     previous attempts did ask for. It repeats after any edit, but takes little time.
//   - [Attempt] runs the conversion with that, so only repeats if one of these changes.
//
// Once an attempt succeeds, those that follow do nothing. Others use the output of [Final].
//
// The output of an attempt has:
//
//	result/     what the program wrote, see the packages introspect and configure
//	built.json  names of the elements of which it had the artifact, and of the other
//	            things in needed.json
//	needs_code  exists if it could need all contents of the sources
//	final       exists if it asked for nothing
//	skipped     exists instead of the others if an earlier one is final
package steps

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/program"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
	"github.com/sstriker/buildstream-bazel/internal/sliceutil"
)

const (
	gitDescription = "git:description"
	gitRepository  = "git:repository"
	integration    = "integration:"
)

// Dependency has the paths of what there is of another element, if any.
type Dependency struct {
	Interface string `json:"interface"`
	Artifact  string `json:"artifact"`
}

// AttemptInputs are those of an attempt. Paths are relative to the current directory.
type AttemptInputs struct {
	// Program is either configure-element or dry-run-element, and Converter its argument. For
	// plan-integration there is none, and no sources either.
	Program   string `json:"program"`
	Converter string `json:"converter"`
	Rootfs    string `json:"rootfs"`
	// Options are those of the program, apart from what this sets.
	Options map[string]any `json:"options"`
	// Sources is the output of narrow-sources.
	Sources string `json:"sources"`
	// GitStandIn is the program git-stand-in.
	GitStandIn string `json:"git_stand_in"`
	// IntegrationPlan has the outputs of attempts to run plan-integration, if elements have
	// integration commands. IntegrationTools is the directory with integration-replay, or
	// integration-stand-in for plan-integration itself.
	IntegrationPlan  []string `json:"integration_plan"`
	IntegrationTools string   `json:"integration_tools"`
	// Dependencies are the elements in the sandbox, by name.
	Dependencies map[string]Dependency `json:"dependencies"`
	// Known has the names of those of which the interface is known not to suffice.
	Known []string `json:"known"`
	// Discover is whether that isn't known yet. Provide then has all artifacts.
	Discover bool `json:"discover"`
	// Previous has the outputs of earlier attempts, and Given that of Provide.
	Previous []string `json:"previous"`
	// Unless has those of attempts to describe the element with another program. This one is
	// for if that couldn't.
	Unless []string `json:"unless"`
	Given  string   `json:"given"`
	// Configured has the outputs of attempts to configure the element, for dry-run-element.
	Configured []string `json:"configured"`
	// Programs is for elements that run programs of their own, see the package dryrun. The
	// one for the first of these has no artifact.
	Programs *Programs `json:"programs"`
	// Compiler is the output of inspect-compiler, if the result is to have BUILD files.
	Compiler string `json:"compiler"`
	// Times is where to write what took how long. See the file times.go.
	Times string `json:"times"`
	// Unfinished is where to write what another dry run can continue with.
	Unfinished string `json:"unfinished"`
}

// Programs has the outputs of the attempts of the previous dry run, and the artifact with what
// that found.
type Programs struct {
	Attempts []string `json:"attempts"`
	Artifact string   `json:"artifact"`
	// Asks is whether there is another dry run after this one.
	Asks bool `json:"asks"`
	// Unfinished has what each of the attempts wrote for this to continue with, if anything.
	Unfinished []string `json:"unfinished"`
}

// Final returns the output of the attempt that succeeded, or nothing.
func Final(attempts []string) string {
	for _, directory := range attempts {
		if artifact.Exists(directory + "/final") {
			return directory
		}
	}
	return ""
}

// isDescribed returns whether one of the attempts has all that [Describe] needs.
func isDescribed(attempts []string) bool {
	final := Final(attempts)
	return final != "" && artifact.Exists(final+"/result/interface/complete")
}

func writeEmpty(name string) error {
	return os.WriteFile(name, nil, 0o644)
}

func readNames(name string) ([]string, error) {
	if !artifact.Exists(name) {
		return nil, nil
	}
	var result []string
	return result, pyjson.ReadFile(name, &result)
}

type attempt struct {
	*AttemptInputs
	root    string
	work    string
	log     *os.File
	built   map[string]bool
	hasCode bool
	// startsOver is whether continuing after another dry run didn't work.
	startsOver bool
	// messages are the last ones of the program.
	messages []byte
}

// Attempt runs a program that converts or configures an element.
func Attempt(in *AttemptInputs, output string, log *os.File) error {
	for _, name := range []string{in.Times, in.Unfinished} {
		if name == "" {
			continue
		}
		if err := writeEmpty(name); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(output, 0o755); err != nil {
		return err
	}
	if Final(in.Previous) != "" || isDescribed(in.Unless) {
		return writeEmpty(output + "/skipped")
	}
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp(root, ".attempt-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	a := &attempt{AttemptInputs: in, root: root, work: work, log: log, built: map[string]bool{}}
	if err := errors.Join(a.useEarlier(), a.useCompiler()); err != nil {
		return err
	}
	start := time.Now()
	isFinal := false
	if missing := slices.DeleteFunc(artifact.SortedKeys(a.built), a.isAvailable); len(missing) > 0 {
		// An earlier action found that it takes these, so don't try without.
		err = errors.Join(a.check(missing), os.Mkdir(work+"/result", 0o755))
	} else {
		isFinal, err = a.run(output)
	}
	if err != nil {
		return err
	}
	if isFinal {
		if err := writeEmpty(output + "/final"); err != nil {
			return err
		}
	}
	return errors.Join(
		a.addTotal(start),
		os.Rename(work+"/result", output+"/result"),
		pyjson.WriteFile(output+"/built.json", artifact.SortedKeys(a.built)),
	)
}

func (a *attempt) absolute(name string) string {
	if name == "" || filepath.IsAbs(name) {
		return name
	}
	return a.root + "/" + name
}

func (a *attempt) addBuilt(names []string) {
	for _, name := range names {
		a.built[name] = true
	}
}

// useEarlier adds what earlier actions found out.
func (a *attempt) useEarlier() error {
	a.addBuilt(a.Known)
	a.hasCode = a.Given != "" && artifact.Exists(a.Given+"/complete")
	a.Options["kept"] = ""
	if !a.hasCode && a.Given != "" && artifact.Exists(a.Given+"/kept") {
		a.Options["kept"] = a.absolute(a.Given + "/kept")
	}
	if len(a.Previous) > 0 {
		names, err := readNames(a.Previous[len(a.Previous)-1] + "/built.json")
		if err != nil {
			return err
		}
		a.addBuilt(names)
	}
	if a.Programs != nil {
		if first := Final(a.Programs.Attempts); first != "" {
			names, err := readNames(first + "/built.json")
			if err != nil {
				return err
			}
			a.addBuilt(names)
		}
	}
	if configured := Final(a.Configured); configured != "" && artifact.Exists(configured+"/result/changes.json") {
		a.Options["configured"] = a.absolute(configured + "/result")
		names, err := readNames(configured + "/built.json")
		if err != nil {
			return err
		}
		a.addBuilt(names)
	}
	return nil
}

// given returns the path of what [Provide] copied, if something needs it.
func (a *attempt) given(need, name string) string {
	if !a.built[need] || a.Given == "" || !artifact.Exists(a.Given+"/"+name) {
		return ""
	}
	return a.absolute(a.Given + "/" + name)
}

// isAvailable returns whether this has something that didn't suffice as it was.
func (a *attempt) isAvailable(name string) bool {
	switch {
	case strings.HasPrefix(name, integration):
		return true
	case name == gitDescription:
		return a.given(name, "git/descriptions.json") != ""
	case name == gitRepository:
		return a.given(name, "git/repositories") != ""
	}
	return a.artifact(name) != ""
}

// artifact returns the path of one that this has as an input, or that [Provide] copied.
func (a *attempt) artifact(name string) string {
	if directory := a.Dependencies[name].Artifact; directory != "" {
		return a.absolute(directory)
	}
	return a.given(name, "artifacts/"+name)
}

func (a *attempt) writeOptions() error {
	a.Options["git"] = map[string]any{
		"actual":       a.built[gitRepository],
		"descriptions": a.given(gitDescription, "git/descriptions.json"),
		"repositories": a.given(gitRepository, "git/repositories"),
		"stand_in":     a.absolute(a.GitStandIn),
	}
	targets := map[string]any{}
	actual := []any{}
	for _, name := range artifact.SortedKeys(a.built) {
		if d := a.Dependencies[name]; d.Interface != "" {
			targets[name] = a.absolute(d.Interface + "/targets.json")
		}
		if strings.HasPrefix(name, integration) {
			actual = append(actual, name)
		}
	}
	a.Options["targets"] = targets
	if a.Programs != nil {
		programs := map[string]any{
			"asks": a.Programs.Asks, "directory": "", "identifiers": "", "unfinished": a.absolute(a.Unfinished), "continues": a.continues(),
		}
		if final := Final(a.Programs.Attempts); artifact.Exists(final + "/result/programs.json") {
			programs["directory"] = a.absolute(a.Programs.Artifact + "/files")
			programs["identifiers"] = a.absolute(final + "/result/programs.json")
		}
		a.Options["programs"] = programs
	}
	if a.IntegrationTools != "" {
		settings := map[string]any{"actual": actual, "tools": a.absolute(a.IntegrationTools)}
		if len(a.IntegrationPlan) > 0 {
			final := Final(a.IntegrationPlan)
			if final == "" {
				return unfinished(a.IntegrationPlan)
			}
			settings["plan"] = a.absolute(final + "/result/plan.json")
		}
		a.Options["integration"] = settings
	}
	return pyjson.WriteFile(a.work+"/options.json", a.Options)
}

// continues returns the path of what the previous dry run wrote for this to continue with, if
// any. That one didn't have the contents of sources.
func (a *attempt) continues() string {
	i := slices.Index(a.Programs.Attempts, Final(a.Programs.Attempts))
	if i < 0 || i >= len(a.Programs.Unfinished) || a.hasCode || a.startsOver {
		return ""
	}
	info, err := os.Stat(a.Programs.Unfinished[i])
	if err != nil || info.Size() == 0 {
		return ""
	}
	return a.absolute(a.Programs.Unfinished[i])
}

func (a *attempt) runProgram() error {
	arguments := []string{"options.json", a.absolute(a.Rootfs), a.work + "/result"}
	if a.Converter != "" {
		sources := a.Sources
		if a.hasCode {
			sources = a.Given + "/complete"
		}
		arguments = []string{a.absolute(a.Converter), "options.json", a.absolute(sources), a.absolute(a.Rootfs), a.work + "/result"}
	}
	for _, name := range slices.Sorted(maps.Keys(a.Dependencies)) {
		d := a.Dependencies[name]
		directory := a.absolute(d.Interface)
		if a.built[name] || directory == "" {
			directory = a.artifact(name)
		}
		arguments = append(arguments, name+"="+directory)
	}
	command := exec.Command(a.absolute(a.Program), arguments...)
	command.Dir = a.work
	output, err := command.CombinedOutput()
	if timesErr := a.addTimes(output); timesErr != nil {
		return timesErr
	}
	if err != nil {
		// It is only of use then.
		_, _ = a.log.Write(output)
		if a.Converter == "" && command.ProcessState.ExitCode() == 1 {
			// Going on without a plan has the actual programs run. That tells whether these
			// commands do work.
			return errors.Join(os.MkdirAll(a.work+"/result", 0o755), pyjson.WriteFile(a.work+"/result/plan.json", []string{}))
		}
		return fmt.Errorf("%s: %w", filepath.Base(a.Program), err)
	}
	a.messages = summarize(output)
	return errors.Join(os.RemoveAll(a.work+"/stage"), a.keepMessages())
}

// keepMessages writes the last ones of a conversion that failed for good. If the element
// can't be configured separately, others go on without that, so need no such file.
func (a *attempt) keepMessages() error {
	failure, err := readFailure(a.work + "/result")
	if err != nil || failure == nil || failure.Code == notConfigured || !a.hasCode {
		return err
	}
	return os.WriteFile(a.work+"/result/messages", a.messages, 0o644)
}

// summarize returns the last messages of a conversion, after those before that which tell
// about errors. A dry run goes on after these, so there can be much in between.
func summarize(output []byte) []byte {
	start := max(0, len(output)-maximumMessages)
	result := program.Errors(bytes.NewReader(output[:start]), maximumMessages)
	if len(result) > 0 {
		result = append(result, "[...]\n"...)
	}
	return append(result, output[start:]...)
}

// run returns whether the result is final.
func (a *attempt) run(output string) (bool, error) {
	for {
		if err := a.writeOptions(); err != nil {
			return false, err
		}
		if err := a.runProgram(); err != nil {
			return false, err
		}
		if artifact.Exists(a.work + "/result/not_continued") {
			a.startsOver = true
			if err := os.RemoveAll(a.work + "/result"); err != nil {
				return false, err
			}
			continue
		}
		needed, err := readNames(a.work + "/result/needed.json")
		if err != nil {
			return false, err
		}
		needed = slices.DeleteFunc(needed, func(name string) bool { return a.built[name] })
		a.addBuilt(needed)
		if artifact.Exists(a.work+"/result/needed_sources.json") || artifact.Exists(a.work+"/result/needed_headers.json") {
			return false, errors.Join(a.widen(), a.check(needed))
		}
		if !artifact.Exists(a.work + "/result/needed.json") {
			needsCode, err := a.needsCode()
			if needsCode {
				err = a.writeReason(output + "/needs_code")
			}
			return err == nil && !needsCode, err
		}
		if len(needed) == 0 {
			return false, errors.New("this asked again for what it already had")
		}
		if err := a.check(needed); err != nil {
			return false, err
		}
		if slices.ContainsFunc(needed, func(name string) bool { return !a.isAvailable(name) }) {
			return false, nil
		}
		if err := os.RemoveAll(a.work + "/result"); err != nil {
			return false, err
		}
	}
}

// writeReason has the message of the failure and the last ones of the program, for [Needed].
func (a *attempt) writeReason(name string) error {
	failure, err := readFailure(a.work + "/result")
	if err != nil {
		return err
	}
	return os.WriteFile(name, append([]byte(failure.Message+"\n"), a.messages...), 0o644)
}

// widen adds sources that are likely to be needed next, once a few attempts didn't suffice:
// those in the same directories, for the same language. Builds like the one of GCC compile
// one program after the other to generate code with, and each only asks for its own sources.
func (a *attempt) widen() error {
	if len(a.Previous) < attemptsForExact {
		return nil
	}
	file := a.work + "/result/needed_sources.json"
	needed, err := readNames(file)
	if err != nil || len(needed) == 0 {
		return err
	}
	narrowed, err := readNames(a.Sources + "/narrowed.json")
	if err != nil {
		return err
	}
	kind := func(name string) string { return path.Dir(name) + "/*" + path.Ext(name) }
	kinds := map[string]bool{}
	for _, name := range needed {
		kinds[kind(name)] = true
	}
	earlier := map[string]bool{}
	for _, previous := range a.Previous {
		names, err := readNames(previous + "/result/needed_sources.json")
		if err != nil {
			return err
		}
		for _, name := range names {
			earlier[name] = true
		}
	}
	for _, name := range narrowed {
		if kinds[kind(name)] && !earlier[name] {
			needed = append(needed, name)
		}
	}
	return pyjson.WriteFile(file, sliceutil.SortedUnique(needed))
}

// attemptsForExact is how many attempts only get the sources that the previous one needed.
const attemptsForExact = 2

// check fails for artifacts that no attempt gets.
func (a *attempt) check(needed []string) error {
	missing := slices.DeleteFunc(slices.Clone(needed), func(name string) bool {
		return a.Discover || strings.HasPrefix(name, "git:") || a.isAvailable(name)
	})
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("the interfaces of these don't suffice, while needed.json lacks them: %s\n%s", strings.Join(missing, ", "), a.messages)
}

// needsCode returns whether having all code could solve that the conversion failed.
func (a *attempt) needsCode() (bool, error) {
	if a.hasCode {
		return false, nil
	}
	failure, err := readFailure(a.work + "/result")
	return failure != nil && failure.Code != "compiled-code-used" && failure.Code != notConfigured, err
}

const (
	notConfigured = "not-configured-separately"
	// maximumMessages is how many bytes to show of what a conversion wrote.
	maximumMessages = 4000
)

// refused is why a converter doesn't have another result.
type refused struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// readFailure returns nil if a converter didn't refuse.
func readFailure(directory string) (*refused, error) {
	name := directory + "/failure.json"
	if !artifact.Exists(name) {
		return nil, nil
	}
	var result refused
	return &result, pyjson.ReadFile(name, &result)
}
