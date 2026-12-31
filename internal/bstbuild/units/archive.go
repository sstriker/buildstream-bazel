package units

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Member is a file in an archive.
type Member struct {
	Name string
	Data []byte
}

const (
	archiveMagic     = "!<arch>\n"
	thinArchiveMagic = "!<thin>\n"
)

// IsArchive returns whether contents are those of an archive.
func IsArchive(data []byte) bool {
	return bytes.HasPrefix(data, []byte(archiveMagic)) || bytes.HasPrefix(data, []byte(thinArchiveMagic))
}

// ArchiveMembers returns the files in an archive. Thin ones just refer to these.
func ArchiveMembers(path string, data []byte) ([]Member, error) {
	thin := bytes.HasPrefix(data, []byte(thinArchiveMagic))
	data = data[len(archiveMagic):]
	var names string
	var result []Member
	for len(data) > 0 {
		if len(data) < 60 {
			return nil, fmt.Errorf("%s is incomplete", path)
		}
		name := strings.TrimRight(string(data[:16]), " ")
		size, err := strconv.Atoi(strings.TrimRight(string(data[48:58]), " "))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		data = data[60:]
		special := name == "/" || name == "//" || name == "/SYM64/"
		if thin && !special {
			if name, err = longName(name, names); err != nil {
				return nil, fmt.Errorf("%s: %w", path, err)
			}
			file := name
			if !filepath.IsAbs(file) {
				file = filepath.Join(filepath.Dir(path), file)
			}
			contents, err := os.ReadFile(file)
			if err != nil {
				return nil, err
			}
			result = append(result, Member{Name: file, Data: contents})
			continue
		}
		if size < 0 || size > len(data) {
			return nil, fmt.Errorf("%s is incomplete", path)
		}
		contents := data[:size]
		data = data[min(size+size%2, len(data)):]
		switch {
		case name == "//":
			names = string(contents)
		case !special:
			if name, err = longName(name, names); err != nil {
				return nil, fmt.Errorf("%s: %w", path, err)
			}
			result = append(result, Member{Name: name, Data: contents})
		}
	}
	return result, nil
}

// longName returns the name of a member, which may be the offset of the actual one.
func longName(name, names string) (string, error) {
	offset, isLong := strings.CutPrefix(name, "/")
	if !isLong {
		return strings.TrimSuffix(name, "/"), nil
	}
	// Thin archives have an additional slash in the last column for names of 15 characters.
	start, err := strconv.Atoi(strings.TrimRight(offset, " /"))
	if err != nil || start < 0 || start > len(names) {
		return "", fmt.Errorf("invalid name %q", name)
	}
	name, _, _ = strings.Cut(names[start:], "/\n")
	return name, nil
}
