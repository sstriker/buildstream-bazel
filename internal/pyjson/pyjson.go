// Package pyjson writes JSON like Python's json.dump(indent=0,
// sort_keys=True), which files of artifacts and recordings have.
//
// Names of files are not necessarily UTF-8. Python represents other bytes as
// lone surrogates, which encoding/json would replace.
package pyjson

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// surrogate is what Python adds to a byte that is not part of valid UTF-8.
const surrogate = 0xdc00

// Marshal encodes maps with strings as keys, lists, and scalars.
func Marshal(value any) ([]byte, error) {
	var b bytes.Buffer
	if err := write(&b, reflect.ValueOf(value)); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// WriteFile writes a value to a file.
func WriteFile(path string, value any) error {
	data, err := Marshal(value)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// ReadFile reads a file. Strings with bytes that aren't UTF-8 need Decode.
func ReadFile(path string, value any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(protect(data)))
	decoder.UseNumber()
	if err := decoder.Decode(value); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func write(b *bytes.Buffer, v reflect.Value) error {
	for v.IsValid() && v.Kind() == reflect.Interface {
		v = v.Elem()
	}
	if !v.IsValid() {
		b.WriteString("null")
		return nil
	}
	if number, ok := v.Interface().(json.Number); ok {
		b.WriteString(number.String())
		return nil
	}
	switch v.Kind() {
	case reflect.String:
		writeString(b, v.String())
	case reflect.Bool:
		b.WriteString(strconv.FormatBool(v.Bool()))
	case reflect.Int, reflect.Int64:
		b.WriteString(strconv.FormatInt(v.Int(), 10))
	case reflect.Slice:
		return writeItems(b, '[', ']', v.Len(), func(i int) error {
			return write(b, v.Index(i))
		})
	case reflect.Map:
		keys := v.MapKeys()
		sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
		return writeItems(b, '{', '}', len(keys), func(i int) error {
			writeString(b, keys[i].String())
			b.WriteString(": ")
			return write(b, v.MapIndex(keys[i]))
		})
	default:
		return fmt.Errorf("values of type %s are not supported", v.Type())
	}
	return nil
}

func writeItems(b *bytes.Buffer, first, last byte, count int, item func(int) error) error {
	b.WriteByte(first)
	for i := range count {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('\n')
		if err := item(i); err != nil {
			return err
		}
	}
	if count > 0 {
		b.WriteByte('\n')
	}
	b.WriteByte(last)
	return nil
}

var escapes = map[rune]string{'"': `\"`, '\\': `\\`, '\n': `\n`, '\r': `\r`, '\t': `\t`, '\f': `\f`, '\b': `\b`}

func writeString(b *bytes.Buffer, s string) {
	b.WriteByte('"')
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		escaped, special := escapes[r]
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(b, `\u%04x`, surrogate+int(s[i]))
		case special:
			b.WriteString(escaped)
		case r > 0xffff:
			high, low := utf16.EncodeRune(r)
			fmt.Fprintf(b, `\u%04x\u%04x`, high, low)
		case r < ' ' || r > '~':
			fmt.Fprintf(b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
		i += size
	}
	b.WriteByte('"')
}

// Bytes that aren't UTF-8 are in a private use area while encoding/json has
// them, as lone surrogates aren't valid.
const private = 0x10ff00

var (
	escape  = regexp.MustCompile(`\\(?:u[dD][89abAB][0-9a-fA-F]{2}\\u[dD][c-fC-F][0-9a-fA-F]{2}|u[dD][cC][89a-fA-F][0-9a-fA-F]|.)`)
	encoded = regexp.MustCompile(`[\x{10ff80}-\x{10ffff}]`)
)

func protect(data []byte) []byte {
	return escape.ReplaceAllFunc(data, func(match []byte) []byte {
		if len(match) != 6 {
			return match
		}
		code, err := strconv.ParseUint(string(match[2:]), 16, 32)
		if err != nil {
			return match
		}
		return []byte(string(rune(private + code - surrogate)))
	})
}

// Decode returns the bytes of a string that ReadFile provides.
func Decode(s string) string {
	if !strings.ContainsRune(s, '\U0010ff80') && !encoded.MatchString(s) {
		return s
	}
	return encoded.ReplaceAllStringFunc(s, func(match string) string {
		r, _ := utf8.DecodeRuneInString(match)
		return string([]byte{byte(r - private)})
	})
}
