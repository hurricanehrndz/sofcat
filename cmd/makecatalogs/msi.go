package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/richardlehane/mscfb"
)

// msiProperties reads the Property table of the msi at name: ProductName,
// ProductVersion and the rest. Strings are taken as UTF-8, with no codepage
// conversion, which is right for ASCII and for UTF-8 packages; an msi in a
// legacy codepage would need that codepage (the first word of _StringPool)
// mapped to Unicode first.
func msiProperties(name string) (map[string]string, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	doc, err := mscfb.New(f)
	if err != nil {
		return nil, fmt.Errorf("not an msi: %w", err)
	}
	streams := map[string][]byte{}
	for e, nerr := doc.Next(); nerr == nil; e, nerr = doc.Next() {
		switch n := decodeMSIName(e.Name); n {
		case "!_StringPool", "!_StringData", "!Property":
			if streams[n], err = io.ReadAll(doc); err != nil {
				return nil, err
			}
		}
	}
	pool, data, table := streams["!_StringPool"], streams["!_StringData"], streams["!Property"]
	if pool == nil || data == nil || table == nil {
		return nil, errors.New("not an msi: no string pool or Property table")
	}
	strs, refSize, err := msiStrings(pool, data)
	if err != nil {
		return nil, err
	}
	// The table is column-major: every Property reference, then every Value.
	rows := len(table) / (2 * refSize)
	str := func(i int) string {
		id := 0
		for b := range refSize {
			id |= int(table[i*refSize+b]) << (8 * b)
		}
		if id >= len(strs) {
			return ""
		}
		return strs[id]
	}
	props := make(map[string]string, rows)
	for r := range rows {
		props[str(r)] = str(rows + r)
	}
	return props, nil
}

// msiStrings decodes the string pool: the string with id n is at index n,
// and the size of a string reference in a table is returned too.
func msiStrings(pool, data []byte) ([]string, int, error) {
	if len(pool) < 4 {
		return nil, 0, errors.New("msi string pool is truncated")
	}
	refSize := 2
	if pool[3]&0x80 != 0 { // bit 31 of the header: references are 3 bytes
		refSize = 3
	}
	strs := []string{""}
	for p := 4; p+4 <= len(pool); p += 4 {
		size := int(binary.LittleEndian.Uint16(pool[p:]))
		refs := binary.LittleEndian.Uint16(pool[p+2:])
		if size == 0 && refs != 0 {
			// A long string: the next entry is its whole length.
			if p += 4; p+4 > len(pool) {
				return nil, 0, errors.New("msi string pool is truncated")
			}
			size = int(binary.LittleEndian.Uint32(pool[p:]))
		}
		if size < 0 || size > len(data) {
			return nil, 0, errors.New("msi string pool is longer than its data")
		}
		strs = append(strs, string(data[:size]))
		data = data[size:]
	}
	if len(data) != 0 {
		return nil, 0, errors.New("msi string pool is shorter than its data")
	}
	return strs, refSize, nil
}

// msiAlphabet is the 64 characters of a packed stream name.
const msiAlphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz._"

// decodeMSIName unpacks a stream name: U+3800..U+47FF hold two characters of
// msiAlphabet, U+4800..U+483F one, and a leading U+4840 marks a table, which
// becomes the "!" the msi tools write.
func decodeMSIName(name string) string {
	var b strings.Builder
	for _, c := range name {
		switch {
		case c == 0x4840:
			b.WriteByte('!')
		case c >= 0x3800 && c < 0x4800:
			c -= 0x3800
			b.WriteByte(msiAlphabet[c&0x3f])
			b.WriteByte(msiAlphabet[(c>>6)&0x3f])
		case c >= 0x4800 && c < 0x4840:
			b.WriteByte(msiAlphabet[c-0x4800])
		default:
			b.WriteRune(c)
		}
	}
	return b.String()
}
