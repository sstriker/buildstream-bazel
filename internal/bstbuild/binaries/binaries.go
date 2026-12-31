// Package binaries inspects compiled code.
//
// It goes by what the dynamic loader uses, as stripped files may lack the rest.
package binaries

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"strings"
)

const (
	segmentLoad        = 1 // PT_LOAD
	segmentDynamic     = 2 // PT_DYNAMIC
	segmentInterpreter = 3 // PT_INTERP
	entryEnd           = 0 // DT_NULL
	entryNeeded        = 1 // DT_NEEDED
	entryStrings       = 5 // DT_STRTAB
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

// Needed returns the names of the libraries that a program or library loads. The other
// result is false if it isn't either of these, for 64-bit processors.
func Needed(data []byte) ([]string, bool) {
	if !bytes.HasPrefix(data, []byte("\x7fELF\x02\x01")) {
		return nil, false
	}
	all := segments(data)
	var offsets []uint64
	names := uint64(0)
	for _, s := range all {
		if s.kind != segmentDynamic {
			continue
		}
		for entries := at(data, s.offset, s.length); len(entries) >= 16; entries = entries[16:] {
			tag, value := binary.LittleEndian.Uint64(entries), binary.LittleEndian.Uint64(entries[8:])
			if tag == entryEnd {
				break
			}
			switch tag {
			case entryNeeded:
				offsets = append(offsets, value)
			case entryStrings:
				names = value
			}
		}
	}
	// That is the address of the names, of which this needs the offset.
	for _, s := range all {
		if s.kind == segmentLoad && s.address <= names && names < s.address+s.length {
			names += s.offset - s.address
			break
		}
	}
	var result []string
	for _, offset := range offsets {
		name, _, _ := bytes.Cut(at(data, names+offset, 1<<12), []byte{0})
		result = append(result, string(name))
	}
	return result, true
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
