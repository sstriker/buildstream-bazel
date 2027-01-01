package steps

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Workers don't return the messages of actions that succeed, so attempts write those with a
// time to a file. That differs each time, so it is an output of its own, which only
// requested_sources() uses.

// timed matches a message of bstbuild.Build.Log.
var timed = regexp.MustCompile(`(?m)^\[ *(\d+\.\d)\] (.*)$`)

func (a *attempt) addTimes(output []byte) error {
	if a.Times == "" {
		return nil
	}
	file, err := os.OpenFile(a.Times, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	for _, match := range timed.FindAllSubmatch(output, -1) {
		message := match[2][:min(len(match[2]), maximumMessage)]
		if _, err := fmt.Fprintf(file, "[%7s] %s\n", match[1], message); err != nil {
			return err
		}
	}
	return nil
}

const (
	maximumMessage = 100
	// notableTime is how many seconds something has to take to get mentioned.
	notableTime = 5
)

// slowest returns what took a while according to such files, of attempts with that name. A
// message is about what follows, except for the ones that tell that something is done.
func slowest(names []string) ([]string, error) {
	result := []string{}
	for _, name := range names {
		data, err := os.ReadFile(name)
		if err != nil {
			return nil, err
		}
		matches := timed.FindAllStringSubmatch(string(data), -1)
		for i := range len(matches) - 1 {
			start, startErr := strconv.ParseFloat(matches[i][1], 64)
			end, endErr := strconv.ParseFloat(matches[i+1][1], 64)
			if startErr != nil || endErr != nil || end-start < notableTime {
				continue
			}
			result = append(result, fmt.Sprintf("%s: %.0f s from %q to %q",
				strings.TrimSuffix(filepath.Base(name), filepath.Ext(name)), end-start, matches[i][2], matches[i+1][2]))
		}
	}
	return result, nil
}
