package units

import (
	"bytes"
	"debug/elf"
	"errors"
)

// RemovableSections are in all placeholders, as assembly code. Which of these are left once
// a file got installed tells what programs like strip have done to it.
const RemovableSections = "\t.section\t.debug_stand_in,\"\",@progbits\n\t.byte\t0\n" +
	"\t.section\t.comment,\"MS\",@progbits,1\n\t.asciz\t\"stand-in\"\n" +
	"\t.section\t.note,\"\",@note\n\t.byte\t0\n"

// StripOptions returns the options of strip that have done the same to a placeholder that
// commands did, given what is left of it.
func StripOptions(data []byte) ([]string, error) {
	file, err := elf.NewFile(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var result []string
	_, err = file.Symbols()
	hasSymbols := err == nil
	if err != nil && !errors.Is(err, elf.ErrNoSymbols) {
		return nil, err
	}
	switch isObject := file.Type == elf.ET_REL; {
	case !isObject && !hasSymbols:
		result = append(result, "--strip-unneeded")
	case file.Section(".debug_stand_in") == nil:
		result = append(result, "--strip-debug")
	}
	for _, name := range []string{".comment", ".note"} {
		if file.Section(name) == nil {
			result = append(result, "--remove-section="+name)
		}
	}
	return result, nil
}
