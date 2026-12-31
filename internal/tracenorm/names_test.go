package tracenorm

import (
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// formerRandomNameRE is what findRandomNames has to find the same as.
var formerRandomNameRE = regexp.MustCompile(strings.Join([]string{
	// mkstemps() of GCC's driver.
	`(/tmp/cc)([A-Za-z0-9]{6,})(\.[a-zA-Z]+)`,
	// Autoconf: its own programs, config.guess, checks for symlinks, and config.status.
	`(/tmp/cg)([A-Za-z0-9]{6,})()`,
	`(/tmp/(?:am4t|ah|ar|au)|/am4t|/ah)(\w{6})(\b)`,
	`(\bconf)([0-9]+)(\.(?:dir|exe|file)\b|subs\.|\*|")`,
	`(/conf)([A-Za-z0-9]{6})(/(?:conf[a-z]*\.h|defines\.awk|out|stdin|subs1?\.awk)\b)`,
	`(\["rm", "-fr", "\./conf)([A-Za-z0-9]{6})("\])`,
	`(/conf)([A-Za-z0-9]{6})(", [A-Z_|]*\|O_DIRECTORY\b)`,
	// Gettext's autopoint.
	`(\btmpwrk)([0-9]+)(\b)`,
	// CMake: checks of the compiler, and files that it replaces atomically.
	`(\bTryCompile-)([A-Za-z0-9]{6})(\b)`,
	`(\bcmTC_)([0-9a-f]{5})(\b|_)`,
	`(\.tmp)([0-9a-f]{5})(\b)`,
	// The stripper of freedesktop-sdk.
	`(/tmp/tmpfile)([A-Za-z0-9]{6})(\b)`,
}, "|"))

var quotedRE = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"`)

// TestFindRandomNames compares with a single regular expression, for lines of parts of names.
func TestFindRandomNames(t *testing.T) {
	parts := []string{
		"/tmp/cc", "/tmp/cg", "/tmp/am4t", "/tmp/ah", "/tmp/ar", "/tmp/au", "/am4t", "/ah", "conf", "/conf", "/tmp/tmpfile",
		`["rm", "-fr", "./conf`, "tmpwrk", "TryCompile-", "cmTC_", ".tmp", "Ab12Cd", "123456", "12", "0af3b", "x", "_", ".", "/", `"`, " ",
		".s", ".dir", ".exe", ".file", "subs.", "*", "/confdefs.h", "/out", "/subs1.awk", `", O_RDONLY|O_DIRECTORY`, `"]`, "é", "\xff", "/tmp/", "Z",
	}
	random := rand.New(rand.NewPCG(1, 2))
	found := 0
	for range 200000 {
		var b strings.Builder
		for range 1 + random.IntN(8) {
			b.WriteString(parts[random.IntN(len(parts))])
		}
		if random.IntN(50) == 0 {
			// Longer than what gets looked at first.
			b.WriteString("/tmp/cc" + strings.Repeat("a", 230+random.IntN(60)) + ".s")
		}
		line := b.String()
		var want []randomName
		for _, m := range formerRandomNameRE.FindAllStringSubmatchIndex(line, -1) {
			for group := 2; group < len(m); group += 6 {
				if m[group] >= 0 {
					want = append(want, randomName{m[group+2], m[group+3]})
				}
			}
		}
		if got := findRandomNames(line); !slices.Equal(got, want) {
			t.Fatalf("%q: got %v, want %v", line, got, want)
		}
		found += len(want)
	}
	if found < 10000 {
		t.Errorf("only %d names", found)
	}
}

func TestCutQuoted(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for range 100000 {
		var b strings.Builder
		for range random.IntN(12) {
			b.WriteString([]string{`"`, `\`, "a", ", "}[random.IntN(4)])
		}
		line := b.String()
		var want, got []string
		for _, m := range quotedRE.FindAllStringSubmatch(line, -1) {
			want = append(want, m[1])
		}
		for rest := line; ; {
			_, contents, after, ok := cutQuoted(rest)
			if !ok {
				break
			}
			got = append(got, contents)
			rest = after
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%q: got %q, want %q", line, got, want)
		}
	}
}
