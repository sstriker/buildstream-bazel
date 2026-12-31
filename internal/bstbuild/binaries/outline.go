package binaries

import (
	"bytes"
	"cmp"
	"debug/elf"
	"encoding/binary"
	"errors"
	"regexp"
)

// Types of sections that the package elf has no names for.
const (
	gnuAttributes = elf.SectionType(0x6ffffff5)
	// Of ARM and RISC-V, for example.
	machineAttributes = elf.SectionType(0x70000003)
)

// object is one that is being read. Both classes have the same fields, that are of
// different sizes, and in another order.
type object struct {
	data  []byte
	order binary.ByteOrder
	is64  bool
}

func (o *object) read(offset, size uint64, into any) error {
	data := at(o.data, offset, size)
	if data == nil && size > 0 {
		return errors.New("this isn't a complete object")
	}
	return binary.Read(bytes.NewReader(data), o.order, into)
}

func (o *object) header() (*elf.Header64, error) {
	var h elf.Header64
	if o.is64 {
		return &h, o.read(0, uint64(binary.Size(h)), &h)
	}
	var h32 elf.Header32
	err := o.read(0, uint64(binary.Size(h32)), &h32)
	h.Type, h.Shoff, h.Shentsize, h.Shnum = h32.Type, uint64(h32.Shoff), h32.Shentsize, h32.Shnum
	return &h, err
}

func (o *object) sections(h *elf.Header64) ([]elf.Section64, error) {
	result := make([]elf.Section64, h.Shnum)
	size := uint64(h.Shnum) * uint64(h.Shentsize)
	if o.is64 {
		return result, o.read(h.Shoff, size, result)
	}
	small := make([]elf.Section32, h.Shnum)
	err := o.read(h.Shoff, size, small)
	for i, s := range small {
		result[i] = elf.Section64{
			Name: s.Name, Type: s.Type, Flags: uint64(s.Flags), Off: uint64(s.Off), Size: uint64(s.Size),
			Link: s.Link, Info: s.Info, Addralign: uint64(s.Addralign), Entsize: uint64(s.Entsize),
		}
	}
	return result, err
}

func (o *object) symbols(s *elf.Section64) ([]elf.Sym64, error) {
	if o.is64 {
		result := make([]elf.Sym64, s.Size/elf.Sym64Size)
		return result, o.read(s.Off, s.Size, result)
	}
	small := make([]elf.Sym32, s.Size/elf.Sym32Size)
	err := o.read(s.Off, s.Size, small)
	result := make([]elf.Sym64, len(small))
	for i, sym := range small {
		result[i] = elf.Sym64{Name: sym.Name, Info: sym.Info, Other: sym.Other, Shndx: sym.Shndx, Value: uint64(sym.Value), Size: uint64(sym.Size)}
	}
	return result, err
}

func (o *object) encode(value any) []byte {
	if !o.is64 {
		switch v := value.(type) {
		case []elf.Section64:
			small := make([]elf.Section32, len(v))
			for i, s := range v {
				small[i] = elf.Section32{
					Name: s.Name, Type: s.Type, Flags: uint32(s.Flags), Off: uint32(s.Off), Size: uint32(s.Size),
					Link: s.Link, Info: s.Info, Addralign: uint32(s.Addralign), Entsize: uint32(s.Entsize),
				}
			}
			value = small
		case []elf.Sym64:
			small := make([]elf.Sym32, len(v))
			for i, s := range v {
				small[i] = elf.Sym32{Name: s.Name, Info: s.Info, Other: s.Other, Shndx: s.Shndx, Value: uint32(s.Value), Size: uint32(s.Size)}
			}
			value = small
		}
	}
	var buffer bytes.Buffer
	// This can't fail for these types.
	_ = binary.Write(&buffer, o.order, value)
	return buffer.Bytes()
}

// outlineSymbols leaves out the value and size of symbols, and those that just are for
// relocations. It also returns the new index of each.
func outlineSymbols(symbols []elf.Sym64, signatures map[uint32]bool) (result []elf.Sym64, indices map[uint32]uint32, locals uint32) {
	indices = map[uint32]uint32{}
	for i, s := range symbols {
		if elf.ST_TYPE(s.Info) == elf.STT_SECTION && !signatures[uint32(i)] {
			continue
		}
		if elf.SectionIndex(s.Shndx) != elf.SHN_COMMON {
			s.Value, s.Size = 0, min(s.Size, 1)
		}
		if elf.ST_BIND(s.Info) == elf.STB_LOCAL {
			locals++
		}
		indices[uint32(i)] = uint32(len(result))
		result = append(result, s)
	}
	return result, indices, locals
}

// Outline returns an object with the same sections and symbols as the given one, but without
// what is in there, and where. So it remains the same for most edits of the source. Sections
// that aren't empty have a size of a single entry. It fails for what it doesn't support.
func Outline(data []byte) ([]byte, error) {
	if len(data) < elf.EI_NIDENT || string(data[:4]) != elf.ELFMAG {
		return nil, errors.New("this isn't an object")
	}
	o := &object{data: data, order: binary.LittleEndian, is64: elf.Class(data[elf.EI_CLASS]) == elf.ELFCLASS64}
	if elf.Data(data[elf.EI_DATA]) == elf.ELFDATA2MSB {
		o.order = binary.BigEndian
	}
	header, err := o.header()
	if err != nil {
		return nil, err
	}
	if elf.Type(header.Type) != elf.ET_REL || header.Shnum == 0 {
		return nil, errors.New("this isn't an object with a normal number of sections")
	}
	sections, err := o.sections(header)
	if err != nil {
		return nil, err
	}
	signatures := map[uint32]bool{}
	for _, s := range sections {
		if elf.SectionType(s.Type) == elf.SHT_GROUP {
			signatures[s.Info] = true
		}
	}
	contents, err := o.outlineSections(sections, signatures)
	if err != nil {
		return nil, err
	}
	const alignment = 8
	size := uint64(binary.Size(elf.Header64{}))
	if !o.is64 {
		size = uint64(binary.Size(elf.Header32{}))
	}
	result := bytes.Clone(data[:size])
	for i := range sections {
		sections[i].Off = uint64(len(result))
		if len(contents[i]) > 0 {
			result = append(result, contents[i]...)
			result = append(result, make([]byte, -len(result)&(alignment-1))...)
		}
	}
	if o.is64 {
		o.order.PutUint64(result[40:], uint64(len(result)))
	} else {
		o.order.PutUint32(result[32:], uint32(len(result)))
	}
	return append(result, o.encode(sections)...), nil
}

// outlineSections returns the contents that sections should get, and changes the size of these.
func (o *object) outlineSections(sections []elf.Section64, signatures map[uint32]bool) ([][]byte, error) {
	contents := make([][]byte, len(sections))
	var indices map[uint32]uint32
	for i := range sections {
		s := &sections[i]
		switch elf.SectionType(s.Type) {
		case elf.SHT_NULL:
		case elf.SHT_SYMTAB_SHNDX:
			return nil, errors.New("this has too many sections")
		case elf.SHT_SYMTAB:
			symbols, err := o.symbols(s)
			if err != nil {
				return nil, err
			}
			symbols, indices, s.Info = outlineSymbols(symbols, signatures)
			contents[i] = o.encode(symbols)
			s.Size = uint64(len(contents[i]))
		case elf.SHT_STRTAB, elf.SHT_GROUP, elf.SHT_NOTE, gnuAttributes, machineAttributes:
			contents[i] = at(o.data, s.Off, s.Size)
			if uint64(len(contents[i])) != s.Size {
				return nil, errors.New("this isn't a complete object")
			}
		case elf.SHT_NOBITS:
			s.Size = min(s.Size, 1)
		default:
			// The first entry of relocations then is one that does nothing, and the linker
			// takes that of .eh_frame for the end.
			s.Size = min(s.Size, 1) * cmp.Or(s.Entsize, 4)
			s.Flags &^= uint64(elf.SHF_COMPRESSED)
			contents[i] = make([]byte, s.Size)
		}
	}
	for i := range sections {
		if s := &sections[i]; elf.SectionType(s.Type) == elf.SHT_GROUP {
			s.Info = indices[s.Info]
		}
	}
	return contents, nil
}

var (
	mapNumber  = regexp.MustCompile(` *\b0x[0-9a-f]+`)
	mapPadding = regexp.MustCompile(`(?m)^ \*fill\*.*\n`)
)

// OutlineMap does the same for what the linker describes its output in.
func OutlineMap(data []byte) []byte {
	return mapNumber.ReplaceAll(mapPadding.ReplaceAll(data, nil), []byte(" 0x0"))
}
