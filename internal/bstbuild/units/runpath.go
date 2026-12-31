package units

import (
	"bytes"
	"debug/elf"
	"errors"
	"slices"
)

// Runpath is what commands change the directories to, that programs and libraries have to
// search for others. CMake and Meson do so while they install these.
type Runpath struct {
	// Value is empty if there are none anymore.
	Value string `json:"value"`
	// Cleared is whether there are zeros in the place of the rest of the original.
	Cleared bool `json:"cleared,omitempty"`
}

// entry is where the directories are in a file.
type entry struct {
	dynamic, strings *elf.Section
	// index is that of the entry that refers to these, or -1.
	index int
	// size is that of an entry.
	size  int
	start uint64
	value string
}

func findRunpath(data []byte) (*entry, error) {
	file, err := elf.NewFile(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	e := &entry{index: -1, dynamic: file.Section(".dynamic"), strings: file.Section(".dynstr"), size: 16}
	if e.dynamic == nil || e.strings == nil {
		return e, nil
	}
	if file.Class == elf.ELFCLASS32 {
		e.size = 8
	}
	entries, err := e.dynamic.Data()
	if err != nil {
		return nil, err
	}
	names, err := e.strings.Data()
	if err != nil {
		return nil, err
	}
	for i := 0; (i+1)*e.size <= len(entries); i++ {
		var tag, value uint64
		if part := entries[i*e.size:]; e.size == 16 {
			tag, value = file.ByteOrder.Uint64(part), file.ByteOrder.Uint64(part[8:])
		} else {
			tag, value = uint64(file.ByteOrder.Uint32(part)), uint64(file.ByteOrder.Uint32(part[4:]))
		}
		if (elf.DynTag(tag) == elf.DT_RUNPATH || elf.DynTag(tag) == elf.DT_RPATH) && value < uint64(len(names)) {
			text, _, _ := bytes.Cut(names[value:], []byte{0})
			e.index, e.start, e.value = i, e.strings.Offset+value, string(text)
			return e, nil
		}
	}
	return e, nil
}

// RunpathOf returns the directories that a program or library has, separated by colons.
func RunpathOf(data []byte) (string, error) {
	e, err := findRunpath(data)
	if err != nil {
		return "", err
	}
	return e.value, nil
}

// changedRunpath returns what commands did to a placeholder, or nil if they left it as is.
func changedRunpath(data []byte, original string) (*Runpath, error) {
	e, err := findRunpath(data)
	if err != nil || e.value == original {
		return nil, err
	}
	// Names of libraries that the element builds can end the same, though hardly ever do.
	rest := original
	if e.value != "" {
		rest = original[min(len(original), len(e.value)+1):]
	}
	return &Runpath{Value: e.value, Cleared: !bytes.Contains(data, append([]byte(rest), 0))}, nil
}

// Apply returns the contents of a program or library with the same change.
func (r *Runpath) Apply(data []byte) ([]byte, error) {
	e, err := findRunpath(data)
	if err != nil {
		return nil, err
	}
	if e.index < 0 || len(e.value) < len(r.Value) {
		return nil, errors.New("there is no room for directories to search for libraries")
	}
	result := slices.Clone(data)
	text := result[e.start:][:len(e.value)+1]
	if r.Cleared {
		clear(text)
	}
	if r.Value != "" {
		copy(text, r.Value+"\x00")
		return result, nil
	}
	// The ones that follow take its place. The last one is empty.
	entries := result[e.dynamic.Offset:][:e.dynamic.FileSize]
	copy(entries[e.index*e.size:], entries[(e.index+1)*e.size:])
	clear(entries[len(entries)-e.size:])
	return result, nil
}
