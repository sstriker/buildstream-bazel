package tracenorm

import (
	"regexp"
	"strings"
)

// randomName is where the random part of a name is.
type randomName struct{ start, end int }

// randomNames matches names that tools choose at random, or that contain the id of a process.
// The second group is the random part. A match can only start where the prefix is: traces can
// have a hundred megabytes, in which looking for these is a lot faster.
var randomNames = []struct{ prefix, pattern string }{
	// mkstemps() of GCC's driver.
	{"/tmp/", `(/tmp/cc)([A-Za-z0-9]{6,})(\.[a-zA-Z]+)`},
	// Autoconf: its own programs, config.guess, checks for symlinks, and config.status.
	{"/tmp/", `(/tmp/cg)([A-Za-z0-9]{6,})()`},
	{"/tmp/", `(/tmp/(?:am4t|ah|ar|au))(\w{6})(\b)`},
	{"/am4t", `(/am4t)(\w{6})(\b)`},
	{"/ah", `(/ah)(\w{6})(\b)`},
	{"conf", `(\bconf)([0-9]+)(\.(?:dir|exe|file)\b|subs\.|\*|")`},
	{"/conf", `(/conf)([A-Za-z0-9]{6})(/(?:conf[a-z]*\.h|defines\.awk|out|stdin|subs1?\.awk)\b)`},
	{`["rm", "-fr", "./conf`, `(\["rm", "-fr", "\./conf)([A-Za-z0-9]{6})("\])`},
	{"/conf", `(/conf)([A-Za-z0-9]{6})(", [A-Z_|]*\|O_DIRECTORY\b)`},
	// Gettext's autopoint.
	{"tmpwrk", `(\btmpwrk)([0-9]+)(\b)`},
	// CMake: checks of the compiler, and files that it replaces atomically.
	{"TryCompile-", `(\bTryCompile-)([A-Za-z0-9]{6})(\b)`},
	{"cmTC_", `(\bcmTC_)([0-9a-f]{5})(\b|_)`},
	{".tmp", `(\.tmp)([0-9a-f]{5})(\b)`},
	// The stripper of freedesktop-sdk.
	{"/tmp/", `(/tmp/tmpfile)([A-Za-z0-9]{6})(\b)`},
}

var (
	randomNamePrefixes = uniquePrefixes()
	// These match at the start of a string, or at its second byte. The first byte is for
	// what depends on what comes before a name.
	randomNameAtStartRE = regexp.MustCompile(`^(?:` + randomNamePattern() + `)`)
	randomNameAfterRE   = regexp.MustCompile(`^(?s:.)(?:` + randomNamePattern() + `)`)
)

func uniquePrefixes() []string {
	var result []string
	seen := map[string]bool{}
	for _, n := range randomNames {
		if !seen[n.prefix] {
			seen[n.prefix] = true
			result = append(result, n.prefix)
		}
	}
	return result
}

func randomNamePattern() string {
	var patterns []string
	for _, n := range randomNames {
		patterns = append(patterns, n.pattern)
	}
	return strings.Join(patterns, "|")
}

// findRandomNames returns the random parts of names, in order.
func findRandomNames(s string) []randomName {
	var names []randomName
	// Where each prefix is next, at or after the position.
	next := make([]int, len(randomNamePrefixes))
	for i := range next {
		next[i] = -1
	}
	for position := 0; ; {
		first := len(s)
		for i, prefix := range randomNamePrefixes {
			if next[i] < position {
				if next[i] = strings.Index(s[position:], prefix); next[i] < 0 {
					next[i] = len(s)
				} else {
					next[i] += position
				}
			}
			first = min(first, next[i])
		}
		if first == len(s) {
			return names
		}
		position = first + 1
		if m := matchRandomName(s, first); m != nil {
			position = m[1]
			for group := 2; group < len(m); group += 6 {
				if m[group] >= 0 {
					names = append(names, randomName{m[group+2], m[group+3]})
				}
			}
		}
	}
}

// matchRandomName returns the indices of the groups of a name that starts at a position.
func matchRandomName(s string, start int) []int {
	expression, offset := randomNameAtStartRE, start
	if start > 0 {
		// This can also be in the middle of a character.
		if s[start-1] < 0x80 {
			expression, offset = randomNameAfterRE, start-1
		}
	}
	// The time that this takes depends on the length, even if it doesn't match.
	end := min(len(s), start+256)
	m := expression.FindStringSubmatchIndex(s[offset:end])
	if end < len(s) && (m == nil || offset+m[1] >= end-1) && strings.IndexByte(s[start:end], '"') < 0 {
		// It could go on after that.
		m = expression.FindStringSubmatchIndex(s[offset:])
	}
	for i := range m {
		if m[i] >= 0 {
			m[i] += offset
		}
	}
	return m
}
