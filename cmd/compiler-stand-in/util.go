package main

import (
	"os"
	"path/filepath"
	"strings"
)

func trimNewline(s string) string {
	return strings.TrimRight(s, "\r\n")
}

func hasAnyPrefix(s string, prefixes ...string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// absolute returns the path of a file, given the directory that it is relative to.
func absolute(cwd, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(cwd, path)
}

// writeAtomically replaces a file, or its contents if it isn't a regular file.
// Other processes may use the file at the same time.
func writeAtomically(path string, data []byte, mode os.FileMode) error {
	if info, err := os.Stat(path); err == nil && !info.Mode().IsRegular() {
		return os.WriteFile(path, data, mode)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".stand-in-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Chmod(f.Name(), mode); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// appendLines adds to a file that other processes may add to as well.
func appendLines(path string, lines ...string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = f.WriteString(strings.Join(lines, "\n") + "\n")
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

// expandArguments replaces those that refer to a file with others, like GCC does.
func expandArguments(args []string) []string {
	var result []string
	for _, a := range args {
		name, ok := strings.CutPrefix(a, "@")
		if !ok {
			result = append(result, a)
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			result = append(result, a)
			continue
		}
		result = append(result, expandArguments(splitArguments(string(data)))...)
	}
	return result
}

// splitArguments splits text at white space that isn't in quotes.
func splitArguments(text string) []string {
	var result []string
	var word strings.Builder
	var quote byte
	started := false
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case c == '\\' && i+1 < len(text):
			i++
			word.WriteByte(text[i])
			started = true
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			quote, started = c, true
		case quote == 0 && strings.IndexByte(" \t\r\n\v\f", c) >= 0:
			if started {
				result = append(result, word.String())
				word.Reset()
				started = false
			}
		default:
			word.WriteByte(c)
			started = true
		}
	}
	if started {
		result = append(result, word.String())
	}
	return result
}

// replaceInFile replaces each text by the one that follows it in the list.
func replaceInFile(path string, texts []string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return os.WriteFile(path, []byte(strings.NewReplacer(texts...).Replace(string(data))), 0o644)
}
