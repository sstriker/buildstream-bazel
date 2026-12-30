package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type member struct {
	name string
	data []byte
}

const (
	archiveMagic     = "!<arch>\n"
	thinArchiveMagic = "!<thin>\n"
)

func isArchive(data []byte) bool {
	return bytes.HasPrefix(data, []byte(archiveMagic)) || bytes.HasPrefix(data, []byte(thinArchiveMagic))
}

// archiveMembers returns the files in an archive. Thin ones just refer to these.
func archiveMembers(path string, data []byte) ([]member, error) {
	thin := bytes.HasPrefix(data, []byte(thinArchiveMagic))
	data = data[len(archiveMagic):]
	var names string
	var result []member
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
			file := absolute(filepath.Dir(path), name)
			contents, err := os.ReadFile(file)
			if err != nil {
				return nil, err
			}
			result = append(result, member{name: file, data: contents})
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
			result = append(result, member{name: name, data: contents})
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
	start, err := strconv.Atoi(offset)
	if err != nil || start < 0 || start > len(names) {
		return "", fmt.Errorf("invalid name %q", name)
	}
	name, _, _ = strings.Cut(names[start:], "/\n")
	return name, nil
}
