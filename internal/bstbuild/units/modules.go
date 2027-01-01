package units

import (
	"regexp"
	"strings"
)

// ModuleLines matches lines with which code is part of a module of C++, or imports one.
const ModuleLines = `^[ \t]*(?:export[ \t]+)?(?:module|import)[ \t]+[\w.:]+[ \t]*(?:\[\[.*\]\][ \t]*)?;.*$`

var moduleLine = regexp.MustCompile(`(?m)^[ \t]*(export[ \t]+)?(module|import)[ \t]+([\w.:]+)[ \t]*(?:\[\[.*\]\][ \t]*)?;`)

// Modules returns the name of the module that other code can import if this gets compiled, or
// nothing, and those that it imports. Headers that get imported aren't among these.
func Modules(code []byte) (provided string, imported []string) {
	var own string
	for _, match := range moduleLine.FindAllSubmatch(code, -1) {
		name := string(match[3])
		if string(match[2]) == "import" {
			if strings.HasPrefix(name, ":") {
				name = own + name
			}
			imported = append(imported, name)
			continue
		}
		if strings.HasPrefix(name, ":") {
			// This starts the part that is private.
			continue
		}
		var partition bool
		own, _, partition = strings.Cut(name, ":")
		if len(match[1]) > 0 || partition {
			provided = name
		} else {
			imported = append(imported, name)
		}
	}
	return provided, imported
}
