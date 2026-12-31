package program

import (
	"bufio"
	"io"
	"regexp"
)

var (
	reportsError = regexp.MustCompile(`(?i)(^|[ :])(fatal )?error: |make(\[\d+\])?: \*\*\* |needs a program|undefined reference`)
	// Make mentions these for all that depends on what failed.
	isConsequence = regexp.MustCompile(`^make.*(\*\*\* Waiting for|not remade because)`)
)

// maximumLine is how many bytes [Errors] returns of a line.
const maximumLine = 500

// Errors returns the lines of a log that tell about errors, up to about a number of bytes.
// These come first, as others tend to be due to them.
func Errors(log io.Reader, maximum int) []byte {
	reader := bufio.NewReader(log)
	var result []byte
	before, seen := "", map[string]bool{}
	for len(result) < maximum {
		line, err := reader.ReadString('\n')
		if err != nil && line == "" {
			break
		}
		// Each directory that something builds in can lack the same file.
		if isConsequence.MatchString(line) || seen[line] {
			before = ""
			continue
		}
		if !reportsError.MatchString(line) {
			before = line
			continue
		}
		seen[line] = true
		// What failed tends to write why right before Make does.
		for _, l := range []string{before, line} {
			if len(l) > maximumLine {
				l = l[:maximumLine] + "[...]\n"
			}
			result = append(result, l...)
		}
		before = ""
	}
	return result
}
