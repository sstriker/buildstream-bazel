// Package binaries inspects compiled code.
//
// It goes by what the dynamic loader uses, as stripped files may lack the rest.
package binaries

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"io"
	"os"
	"slices"
	"strings"
)

const (
	segmentLoad        = 1  // PT_LOAD
	segmentDynamic     = 2  // PT_DYNAMIC
	segmentInterpreter = 3  // PT_INTERP
	entryEnd           = 0  // DT_NULL
	entryNeeded        = 1  // DT_NEEDED
	entryStrings       = 5  // DT_STRTAB
	entrySearched      = 15 // DT_RPATH
	entrySearchedLast  = 29 // DT_RUNPATH
	entrySize          = 16

	elf64 = "\x7fELF\x02\x01"
)

// IsCompiled returns whether a file has compiled code, or is an archive of that.
func IsCompiled(name string) (bool, error) {
	file, err := os.Open(name)
	if err != nil {
		return false, err
	}
	defer file.Close()
	magic, err := io.ReadAll(io.LimitReader(file, 8))
	if err != nil {
		return false, err
	}
	for _, prefix := range []string{"\x7fELF", "!<arch>\n", "!<thin>\n"} {
		if strings.HasPrefix(string(magic), prefix) {
			return true, nil
		}
	}
	return false, nil
}

type segment struct {
	kind                    uint32
	offset, address, length uint64
}

// at returns part of the data, which is shorter if there is no more.
func at(data []byte, offset, length uint64) []byte {
	size := uint64(len(data))
	if offset > size {
		return nil
	}
	return data[offset:min(size, offset+min(length, size))]
}

func segments(data []byte) []segment {
	header := at(data, 0, 64)
	if len(header) < 64 {
		return nil
	}
	offset, size := binary.LittleEndian.Uint64(header[32:]), uint64(binary.LittleEndian.Uint16(header[54:]))
	var result []segment
	for i := range uint64(binary.LittleEndian.Uint16(header[56:])) {
		entry := at(data, offset+i*size, 56)
		if len(entry) < 56 {
			break
		}
		result = append(result, segment{
			binary.LittleEndian.Uint32(entry), binary.LittleEndian.Uint64(entry[8:]),
			binary.LittleEndian.Uint64(entry[16:]), binary.LittleEndian.Uint64(entry[32:]),
		})
	}
	return result
}

// dynamicEntry is one of those that tell the dynamic loader what to do.
type dynamicEntry struct {
	offset, tag, value uint64
}

// dynamicEntries returns those of a program or library, and the offset of the strings that
// they refer to.
func dynamicEntries(data []byte) (entries []dynamicEntry, names uint64) {
	all := segments(data)
	for _, s := range all {
		if s.kind != segmentDynamic {
			continue
		}
		for offset := s.offset; offset+entrySize <= s.offset+s.length; offset += entrySize {
			raw := at(data, offset, entrySize)
			if len(raw) < entrySize {
				break
			}
			entry := dynamicEntry{offset, binary.LittleEndian.Uint64(raw), binary.LittleEndian.Uint64(raw[8:])}
			if entry.tag == entryEnd {
				break
			}
			if entry.tag == entryStrings {
				names = entry.value
			}
			entries = append(entries, entry)
		}
	}
	// That is the address of the names, of which this needs the offset.
	for _, s := range all {
		if s.kind == segmentLoad && s.address <= names && names < s.address+s.length {
			names += s.offset - s.address
			break
		}
	}
	return entries, names
}

func stringAt(data []byte, offset uint64) string {
	name, _, _ := bytes.Cut(at(data, offset, 1<<12), []byte{0})
	return string(name)
}

// Needed returns the names of the libraries that a program or library loads. The other
// result is false if it isn't either of these, for 64-bit processors.
func Needed(data []byte) ([]string, bool) {
	if !bytes.HasPrefix(data, []byte(elf64)) {
		return nil, false
	}
	entries, names := dynamicEntries(data)
	var result []string
	for _, entry := range entries {
		if entry.tag == entryNeeded {
			result = append(result, stringAt(data, names+entry.value))
		}
	}
	return result, true
}

// KeepSearched removes directories in which a program or library looks for others from the
// data, and returns whether there were any.
func KeepSearched(data []byte, keep func(directory string) bool) bool {
	if !bytes.HasPrefix(data, []byte(elf64)) {
		return false
	}
	entries, names := dynamicEntries(data)
	changed, removed := false, 0
	for _, entry := range entries {
		moved := entry.offset - uint64(removed)*entrySize
		if entry.tag == entrySearched || entry.tag == entrySearchedLast {
			all := stringAt(data, names+entry.value)
			kept := strings.Join(slices.DeleteFunc(strings.Split(all, ":"), func(d string) bool { return !keep(d) }), ":")
			if kept != all {
				changed = true
				value := at(data, names+entry.value, uint64(len(all)))
				clear(value)
				copy(value, kept)
			}
			if kept == "" {
				removed++
				continue
			}
		}
		if removed > 0 {
			copy(data[moved:], data[entry.offset:entry.offset+entrySize])
		}
	}
	// There has to be an end already, so there is one more than needed now.
	for _, entry := range entries[len(entries)-removed:] {
		clear(data[entry.offset : entry.offset+entrySize])
	}
	return changed
}

// IsProgram returns whether compiled code is something to run, as opposed to a library.
// Libraries that can be executed as well count, so go by their name.
func IsProgram(data []byte) bool {
	if len(data) < 64 || !bytes.HasPrefix(data, []byte("\x7fELF")) || data[16] != 2 && data[16] != 3 {
		return false
	}
	if data[4] == 2 {
		for _, s := range segments(data) {
			if s.kind == segmentInterpreter {
				return true
			}
		}
		return false
	}
	offset := uint64(binary.LittleEndian.Uint32(data[28:]))
	size := uint64(binary.LittleEndian.Uint16(data[42:]))
	for i := range uint64(binary.LittleEndian.Uint16(data[44:])) {
		if entry := at(data, offset+i*size, 4); len(entry) == 4 && binary.LittleEndian.Uint32(entry) == segmentInterpreter {
			return true
		}
	}
	return false
}

// IsLoadable returns whether compiled code is a program or shared library, as opposed to an
// object or anything else.
func IsLoadable(data []byte) bool {
	return len(data) >= 64 && bytes.HasPrefix(data, []byte("\x7fELF")) && (data[16] == 2 || data[16] == 3)
}

// Linker32 is the name that the linker has for the 32-bit machine.
const Linker32 = "elf_i386"

// LinkerMachine returns what the linker calls the machine that an object is for.
func LinkerMachine(name string) (string, error) {
	f, err := elf.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if f.Machine == elf.EM_386 {
		return Linker32, nil
	}
	return "elf_x86_64", nil
}
